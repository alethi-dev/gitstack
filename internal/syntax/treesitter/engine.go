package treesitter

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// rawCapture is one capture hit straight off the query cursor, before overlap
// resolution: a byte range plus its tree-sitter capture name.
type rawCapture struct {
	start   uint32
	end     uint32
	capture string
	order   int // cursor iteration order; lower wins ties (query precedence)
}

// runtime is the process-wide wazero runtime + WASI host. It is created once
// (lazily) and shared by every grammar instance. The runtime and compiled
// modules are immutable after creation, so sharing them across goroutines is
// safe; only the per-call module instance carries mutable parser state.
var (
	rtOnce sync.Once
	rtVal  wazero.Runtime
	rtErr  error

	// compiledByLang caches one CompiledModule per langID. Compiling (decode +
	// JIT/ahead-of-time) is the expensive step; instantiating an instance from a
	// compiled module is cheap. sync.Map fits the write-once / read-many access.
	compiledByLang sync.Map // langID string -> wazero.CompiledModule
)

func sharedRuntime() (wazero.Runtime, error) {
	rtOnce.Do(func() {
		ctx := context.Background()
		// Interpreter vs. optimizing compiler is chosen by wazero from the
		// platform; the default config picks the compiler where supported and
		// falls back to the interpreter elsewhere. CoreFeaturesV2 matches what the
		// tree-sitter wasm modules were built against.
		cfg := wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2).
			WithMemoryLimitPages(1024) // 64 MiB ceiling per instance
		r := wazero.NewRuntimeWithConfig(ctx, cfg)
		if _, err := wasi_snapshot_preview1.Instantiate(ctx, r); err != nil {
			rtErr = fmt.Errorf("treesitter: instantiating WASI: %w", err)
			return
		}
		rtVal = r
	})
	return rtVal, rtErr
}

// compiledModule returns the cached CompiledModule for langID, compiling and
// caching it on first use. The bundle's wasm bytes come from the registry.
func compiledModule(langID string) (wazero.CompiledModule, error) {
	if cm, ok := compiledByLang.Load(langID); ok {
		return cm.(wazero.CompiledModule), nil
	}
	b, ok := registry[langID]
	if !ok {
		return nil, fmt.Errorf("treesitter: no grammar bundled for %q", langID)
	}
	r, err := sharedRuntime()
	if err != nil {
		return nil, err
	}
	cm, err := r.CompileModule(context.Background(), b.wasm)
	if err != nil {
		return nil, fmt.Errorf("treesitter: compiling %q grammar: %w", langID, err)
	}
	// Resolve the rare race where two goroutines compile concurrently: keep the
	// first stored, close ours if we lost.
	if actual, loaded := compiledByLang.LoadOrStore(langID, cm); loaded {
		_ = cm.Close(context.Background())
		return actual.(wazero.CompiledModule), nil
	}
	return cm, nil
}

// instance is a single WASI module instance bound to one grammar. It owns its
// own linear memory and is NOT goroutine-safe: each Highlight call creates and
// closes its own instance, so no mutable parser state is ever shared.
type instance struct {
	ctx  context.Context
	mod  api.Module
	lang string
}

func newInstance(langID string) (*instance, error) {
	cm, err := compiledModule(langID)
	if err != nil {
		return nil, err
	}
	r, err := sharedRuntime()
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	// Reactor modules export _initialize (not _start); it must run once per
	// instance to set up the C runtime (heap, globals) before any export call.
	// WithName("") allows many concurrent instances (named modules must be
	// unique within a runtime).
	cfg := wazero.NewModuleConfig().WithName("").WithStartFunctions("_initialize")
	mod, err := r.InstantiateModule(ctx, cm, cfg)
	if err != nil {
		return nil, fmt.Errorf("treesitter: instantiating %q instance: %w", langID, err)
	}
	return &instance{ctx: ctx, mod: mod, lang: langID}, nil
}

func (in *instance) close() {
	_ = in.mod.Close(in.ctx)
}

func (in *instance) fn(name string) (api.Function, error) {
	f := in.mod.ExportedFunction(name)
	if f == nil {
		return nil, fmt.Errorf("treesitter: %q missing export %q", in.lang, name)
	}
	return f, nil
}

func (in *instance) call(name string, args ...uint64) (uint64, error) {
	f, err := in.fn(name)
	if err != nil {
		return 0, err
	}
	res, err := f.Call(in.ctx, args...)
	if err != nil {
		return 0, fmt.Errorf("treesitter: calling %q: %w", name, err)
	}
	if len(res) == 0 {
		return 0, nil
	}
	return res[0], nil
}

// alloc writes b into the module's linear memory via the wasm malloc and
// returns the pointer plus a free closure. Caller must call free.
func (in *instance) alloc(b []byte) (ptr uint32, free func(), err error) {
	size := uint64(len(b))
	p, err := in.call("malloc", size)
	if err != nil {
		return 0, nil, err
	}
	if len(b) > 0 && !in.mod.Memory().Write(uint32(p), b) {
		_, _ = in.call("free", p)
		return 0, nil, errors.New("treesitter: writing to wasm memory failed")
	}
	return uint32(p), func() { _, _ = in.call("free", p) }, nil
}

// readBytes reads exactly n bytes at ptr from linear memory as a string. Used
// for capture names: ts_query_capture_name_for_id returns the length
// out-of-band, so we read precisely that many bytes (the name is not
// NUL-terminated in a way we rely on).
func (in *instance) readBytes(ptr, n uint32) (string, bool) {
	b, ok := in.mod.Memory().Read(ptr, n)
	if !ok {
		return "", false
	}
	return string(b), true
}

// captures parses src with the grammar, runs the bundled highlight query, and
// returns every capture in cursor order with byte ranges and names. This is the
// raw structural read; overlap resolution happens in render.go.
//
// The query MUST be predicate-free: the cursor returns raw matches and this
// engine does not evaluate (#match?)/(#eq?) predicates (see queries/*/*.scm
// headers). Patterns that rely on predicates would over-fire.
func captures(langID string, src, query []byte) ([]rawCapture, error) {
	in, err := newInstance(langID)
	if err != nil {
		return nil, err
	}
	defer in.close()

	// Load the language: tree_sitter_<lang>() returns a *TSLanguage pointer.
	langPtr, err := in.call("tree_sitter_" + langID)
	if err != nil {
		return nil, err
	}

	parser, err := in.call("ts_parser_new")
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = in.call("ts_parser_delete", parser) }()

	okSet, err := in.call("ts_parser_set_language", parser, langPtr)
	if err != nil {
		return nil, err
	}
	if okSet == 0 {
		return nil, fmt.Errorf("treesitter: %q language version incompatible with runtime", langID)
	}

	// Copy the source into wasm memory and parse it.
	srcPtr, freeSrc, err := in.alloc(src)
	if err != nil {
		return nil, err
	}
	defer freeSrc()
	tree, err := in.call("ts_parser_parse_string", parser, 0 /*old tree*/, uint64(srcPtr), uint64(len(src)))
	if err != nil {
		return nil, err
	}
	if tree == 0 {
		return nil, errors.New("treesitter: parse produced no tree")
	}
	defer func() { _, _ = in.call("ts_tree_delete", tree) }()

	// ts_tree_root_node writes a TSNode (by-value return slot) into a
	// caller-provided buffer. sizeof(TSNode) comes from the module itself
	// (grammars/abi.c) so the C compiler owns the layout.
	nodeSize, err := in.call("gs_sizeof_node")
	if err != nil {
		return nil, err
	}
	rootPtr, err := in.call("malloc", nodeSize)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = in.call("free", rootPtr) }()
	if _, err := in.call("ts_tree_root_node", rootPtr, tree); err != nil {
		return nil, err
	}

	// Compile the query. ts_query_new(lang, src, len, *errOffset, *errType).
	q, free, err := in.newQuery(langPtr, query)
	if err != nil {
		return nil, err
	}
	defer free()

	cursor, err := in.call("ts_query_cursor_new")
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = in.call("ts_query_cursor_delete", cursor) }()
	if _, err := in.call("ts_query_cursor_exec", cursor, q, uint64(rootPtr)); err != nil {
		return nil, err
	}

	return in.collectCaptures(q, cursor)
}

// newQuery compiles the highlight query against langPtr, surfacing tree-sitter
// query compile errors. Returns the query pointer and a free closure.
func (in *instance) newQuery(langPtr uint64, query []byte) (q uint64, free func(), err error) {
	errOffPtr, err := in.call("malloc", 4)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _, _ = in.call("free", errOffPtr) }()
	errTypePtr, err := in.call("malloc", 4)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _, _ = in.call("free", errTypePtr) }()

	qPtr, freeSrc, err := in.alloc(query)
	if err != nil {
		return 0, nil, err
	}
	defer freeSrc()

	q, err = in.call("ts_query_new", langPtr, uint64(qPtr), uint64(len(query)), errOffPtr, errTypePtr)
	if err != nil {
		return 0, nil, err
	}
	errType, ok := in.mod.Memory().ReadUint32Le(uint32(errTypePtr))
	if !ok {
		return 0, nil, errors.New("treesitter: reading query error type failed")
	}
	if errType != 0 {
		off, _ := in.mod.Memory().ReadUint32Le(uint32(errOffPtr))
		return 0, nil, fmt.Errorf("treesitter: query compile error type %d at byte %d", errType, off)
	}
	if q == 0 {
		return 0, nil, errors.New("treesitter: query compilation returned null")
	}
	return q, func() { _, _ = in.call("ts_query_delete", q) }, nil
}

// collectCaptures drives ts_query_cursor_next_match, reading each match's
// captures via the module's own gs_* accessors (grammars/abi.c) and resolving
// their byte ranges + names. The engine never mirrors the wasm32 layout of
// TSQueryMatch / TSQueryCapture: struct sizes and field reads all happen in C
// inside the module, so an upstream repack cannot silently corrupt them.
func (in *instance) collectCaptures(q, cursor uint64) ([]rawCapture, error) {
	// TSQueryMatch scratch buffer (sizeof from the module) reused across
	// iterations.
	matchSize, err := in.call("gs_sizeof_query_match")
	if err != nil {
		return nil, err
	}
	matchPtr, err := in.call("malloc", matchSize)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = in.call("free", matchPtr) }()

	// Scratch for ts_query_capture_name_for_id's out length (uint32).
	lenPtr, err := in.call("malloc", 4)
	if err != nil {
		return nil, err
	}
	defer func() { _, _ = in.call("free", lenPtr) }()

	nameCache := map[uint32]string{}
	var out []rawCapture
	order := 0
	for {
		more, err := in.call("ts_query_cursor_next_match", cursor, matchPtr)
		if err != nil {
			return nil, err
		}
		if more == 0 {
			break
		}
		captureCount, err := in.call("gs_match_capture_count", matchPtr)
		if err != nil {
			return nil, err
		}
		capturesPtr, err := in.call("gs_match_captures", matchPtr)
		if err != nil {
			return nil, err
		}
		for i := uint64(0); i < captureCount; i++ {
			idx, err := in.call("gs_capture_index", capturesPtr, i)
			if err != nil {
				return nil, err
			}
			name, err := in.captureName(q, uint32(idx), uint32(lenPtr), nameCache)
			if err != nil {
				return nil, err
			}
			start, err := in.call("gs_capture_start_byte", capturesPtr, i)
			if err != nil {
				return nil, err
			}
			end, err := in.call("gs_capture_end_byte", capturesPtr, i)
			if err != nil {
				return nil, err
			}
			out = append(out, rawCapture{
				start:   uint32(start),
				end:     uint32(end),
				capture: name,
				order:   order,
			})
			order++
		}
	}
	return out, nil
}

// captureName resolves a capture index to its name, memoizing per query.
func (in *instance) captureName(q uint64, id, lenPtr uint32, cache map[uint32]string) (string, error) {
	if n, ok := cache[id]; ok {
		return n, nil
	}
	namePtr, err := in.call("ts_query_capture_name_for_id", q, uint64(id), uint64(lenPtr))
	if err != nil {
		return "", err
	}
	n, ok := in.mod.Memory().ReadUint32Le(lenPtr)
	if !ok {
		return "", errors.New("treesitter: reading capture name length failed")
	}
	name, ok := in.readBytes(uint32(namePtr), n)
	if !ok {
		return "", errors.New("treesitter: reading capture name failed")
	}
	cache[id] = name
	return name, nil
}
