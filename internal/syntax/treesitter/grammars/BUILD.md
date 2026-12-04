# Building per-grammar tree-sitter WASM modules

Each bundled grammar is compiled to ONE small, self-contained WASI **reactor**
module (`<grammar>.wasm`) that statically links the tree-sitter runtime plus
just that grammar. This differs deliberately from upstream
`malivvan/tree-sitter`, which links all ~22 grammars into one ~26 MB `ts.wasm`.
Our engine (`../engine.go`) lazily compiles one module per language, so we pay
only for the grammars actually browsed.

The `<grammar>.wasm` artifacts are committed (they are embedded via `//go:embed`
in `../embed.go`) and are the only build output kept in-tree. **The grammar C is
NOT vendored** — `build.sh` fetches it from pinned upstream sources at build
time. Provenance and exact commit SHAs live in `../licenses/NOTICE.md`.

The one piece of first-party C, `./abi.c`, IS vendored: it exports tiny `gs_*`
accessors (sizeof/field reads for `TSQueryMatch` / `TSQueryCapture` / `TSNode`)
so the engine never mirrors wasm32 struct layout in Go. It is compiled into
every grammar module.

## Prerequisites

- `bash`, `curl`, `tar`.
- `zig` (provides `zig cc`, a self-contained clang + lld + musl cross
  toolchain). No `emcc` / `tree-sitter` CLI needed. Verified with zig 0.15.2.
- Network access to `codeload.github.com` to fetch the pinned tarballs.

`zig cc` writes to a global cache outside the repo; `build.sh` defaults
`ZIG_GLOBAL_CACHE_DIR` / `ZIG_LOCAL_CACHE_DIR` to a temp dir if unset, so it
works under a sandbox.

## Fetch-from-upstream flow

`build.sh` carries the pinned manifest (see below). For each grammar it:

1. Downloads the **runtime** tarball (`tree-sitter/tree-sitter` @ `v0.24.7`,
   or the grammar's own pin; each ref fetched once and cached for the run) and the **grammar** tarball (pinned by
   exact commit SHA) from `codeload.github.com` into a temp work dir, e.g.
   `curl -fsSL https://codeload.github.com/<owner>/<repo>/tar.gz/<sha> | tar -xz`.
2. Compiles in place against the extracted upstream layout. Each grammar's
   `#include "tree_sitter/parser.h"` resolves natively from the grammar's own
   `src/tree_sitter/` directory; no include rewriting or source flattening is
   needed (unlike the old in-tree `csrc/` layout). The include search path is:
   - `-I <runtime>/lib/src` — runtime internal headers (`array.h`, `alloc.h`,
     the runtime's own `parser.h`, …) and the `lib.c` amalgamation source.
   - `-I <runtime>/lib/include` — the runtime's public `tree_sitter/api.h`.
   - `-I <grammar>/<subdir>` — the grammar's bundled `tree_sitter/*.h`,
     `tag.h` (html), etc.
3. Writes `./<grammar>.wasm`.

The temp work dir is removed on exit. Rebuilds are reproducible: every source is
pinned by full commit SHA (the runtime by tag, whose resolved commit is recorded
in `../licenses/NOTICE.md`), with `-Oz`, `--strip-debug`, and the same export
set, so a rebuild reproduces the same grammar versions and the hand-authored
highlight queries keep matching.

## Pinned manifest

The runtime is `tree-sitter/tree-sitter` at tag **v0.24.7**, except templ and
gsx, which link **v0.25.10** (their grammars are generated at ABI 15, which
v0.24.7 cannot load; a manifest line names its runtime as a fifth field). The
14 grammars
(id → repo @ commit, src subdir, exported symbol) are encoded in `build.sh` and
documented with exact SHAs in `../licenses/NOTICE.md`:

| id | repo | src subdir | files | notes |
|----|------|-----------|-------|-------|
| python | tree-sitter/tree-sitter-python | `src` | parser.c, scanner.c | |
| go | tree-sitter/tree-sitter-go | `src` | parser.c | parser-only |
| javascript | tree-sitter/tree-sitter-javascript | `src` | parser.c, scanner.c | |
| bash | tree-sitter/tree-sitter-bash | `src` | parser.c, scanner.c | |
| css | tree-sitter/tree-sitter-css | `src` | parser.c, scanner.c | |
| html | tree-sitter/tree-sitter-html | `src` | parser.c, scanner.c, tag.h | grammar-local `tag.h` |
| rust | tree-sitter/tree-sitter-rust | `src` | parser.c, scanner.c | |
| json | tree-sitter/tree-sitter-json | `src` | parser.c | parser-only |
| typescript | tree-sitter/tree-sitter-typescript | `typescript/src` | parser.c, scanner.c | shared `common/scanner.h` |
| tsx | tree-sitter/tree-sitter-typescript | `tsx/src` | parser.c, scanner.c | same shared `common/scanner.h` |
| yaml | tree-sitter-grammars/tree-sitter-yaml | `src` | parser.c, scanner.c (+ schema.core.c) | tag v0.7.0; assert.h patch |
| markdown | tree-sitter-grammars/tree-sitter-markdown | `tree-sitter-markdown/src` | parser.c, scanner.c | tag v0.3.2; BLOCK grammar only |
| templ | vrischmann/tree-sitter-templ | `src` | parser.c, scanner.c | runtime v0.25.10 |
| gsx | grindlemire/go-tui | `editor/tree-sitter-gsx/src` | parser.c | parser-only; runtime v0.25.10 |

### Per-grammar quirks `build.sh` handles

- **typescript / tsx** — `scanner.c` does `#include "../../common/scanner.h"`.
  That shared header lives in the same repo tarball; because we compile in the
  extracted tree, the relative path resolves natively (no flattening/rewriting).
  `common/scanner.h` itself does `#include "tree_sitter/parser.h"`, which
  resolves via `-I <grammar>/<subdir>`.
- **yaml** — `scanner.c` pulls in its schema with a `_file(YAML_SCHEMA)` macro
  that defaults to `core` → `src/schema.core.c`. That file is fetched in the
  tarball and `#include`d by the scanner (NOT compiled separately). The scanner
  calls `assert()` but omits `#include <assert.h>` at this pin, so `build.sh`
  prepends that include after fetching.
- **html** — `scanner.c` does `#include "tag.h"`, a grammar-local header in
  `src/`; it resolves via `-I <grammar>/src`.
- **go / json** — parser-only (no `scanner.c`); `build.sh` omits the scanner
  automatically.
- **markdown** — split grammar. We build only the BLOCK grammar
  (`tree-sitter-markdown/src`), which exports `tree_sitter_markdown`. The inline
  grammar is intentionally not bundled (see `../licenses/NOTICE.md`).

## Build

```bash
./build.sh            # rebuild all 14 grammars from pinned upstream
./build.sh python     # rebuild a single grammar
```

`build.sh` runs the recipe below per grammar (grammars with no external scanner
omit `scanner.c` automatically); `$RT` is the extracted runtime dir and `$SRC`
is the grammar's `<subdir>`:

```bash
zig cc \
  --target=wasm32-wasi-musl -mexec-model=reactor \
  -I "$RT/lib/src" \
  -I "$RT/lib/include" \
  -I "$SRC" \
  "$RT/lib/src/lib.c" \
  ./abi.c \
  "$SRC/parser.c" \
  "$SRC/scanner.c" \
  -o python.wasm \
  -Oz -fPIC \
  -Wl,--no-entry -Wl,-z -Wl,stack-size=65536 -Wl,--strip-debug -Wl,--import-symbols \
  -Wl,--export=malloc \
  -Wl,--export=free \
  -Wl,--export=strlen \
  -Wl,--export=ts_parser_new \
  -Wl,--export=ts_parser_parse_string \
  -Wl,--export=ts_parser_set_language \
  -Wl,--export=ts_parser_delete \
  -Wl,--export=ts_language_version \
  -Wl,--export=ts_tree_root_node \
  -Wl,--export=ts_tree_delete \
  -Wl,--export=ts_query_new \
  -Wl,--export=ts_query_delete \
  -Wl,--export=ts_query_cursor_new \
  -Wl,--export=ts_query_cursor_delete \
  -Wl,--export=ts_query_cursor_exec \
  -Wl,--export=ts_query_cursor_next_match \
  -Wl,--export=ts_query_capture_name_for_id \
  -Wl,--export=ts_node_start_byte \
  -Wl,--export=ts_node_end_byte \
  -Wl,--export=ts_node_is_error \
  -Wl,--export=gs_sizeof_query_match \
  -Wl,--export=gs_sizeof_node \
  -Wl,--export=gs_match_capture_count \
  -Wl,--export=gs_match_captures \
  -Wl,--export=gs_capture_index \
  -Wl,--export=gs_capture_start_byte \
  -Wl,--export=gs_capture_end_byte \
  -Wl,--export=tree_sitter_python
```

Notes on the flags:

- `-mexec-model=reactor` produces a library-style module exporting
  `_initialize` (not `_start`). The engine runs `_initialize` once per
  instance via `WithStartFunctions("_initialize")`.
- The `--export` set is the tree-sitter C API surface the engine uses, plus a
  few standard entry points (`strlen`, `ts_language_version`,
  `ts_node_is_error`, `ts_node_start_byte`, `ts_node_end_byte`) kept exported
  as reserved/not-currently-called. Adding a new `ts_*` call to the engine
  means adding the matching `--export` here and rebuilding.
- The `gs_*` exports are the first-party layout accessors from `./abi.c`; the
  engine reads all `TSQueryMatch` / `TSQueryCapture` data through them (and
  sizes its scratch buffers via `gs_sizeof_*`) instead of hardcoding wasm32
  struct offsets in Go.
- `--import-symbols` lets unresolved libc symbols be imported from WASI
  (`wasi_snapshot_preview1`), instantiated once per runtime by the engine.

The resulting `python.wasm` is committed as our build artifact (~580 KB).

## Adding a grammar

1. Add a `manifest_for` case in `build.sh` (id → `owner/repo|commit-sha|src-subdir|symbol`)
   and add the id to `GRAMMAR_IDS`. Record provenance + the exact SHA in
   `../licenses/NOTICE.md`.
2. `./build.sh <grammar>`.
3. Add the embed + `registry[...]` entry in `../embed.go` and a
   `queries/<grammar>/highlights.scm` (predicate-free — see the query header).
```
