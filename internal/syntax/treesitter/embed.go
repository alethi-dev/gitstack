package treesitter

import _ "embed"

// python.wasm is our own single-grammar WASI reactor module: the tree-sitter
// runtime statically linked with just the Python grammar. Built by
// grammars/build.sh; see grammars/BUILD.md for the exact recipe and
// licenses/NOTICE.md for provenance.
//
//go:embed grammars/python.wasm
var pythonWASM []byte

// highlights.scm is the predicate-free Python highlight query (see the file
// header for why predicates are stripped). The engine does NOT evaluate
// (#match?)/(#eq?) predicates, so bundled queries must be predicate-free.
//
//go:embed queries/python/highlights.scm
var pythonQuery []byte

//go:embed grammars/go.wasm
var goWASM []byte

//go:embed queries/go/highlights.scm
var goQuery []byte

//go:embed grammars/javascript.wasm
var javascriptWASM []byte

//go:embed queries/javascript/highlights.scm
var javascriptQuery []byte

//go:embed grammars/bash.wasm
var bashWASM []byte

//go:embed queries/bash/highlights.scm
var bashQuery []byte

//go:embed grammars/css.wasm
var cssWASM []byte

//go:embed queries/css/highlights.scm
var cssQuery []byte

//go:embed grammars/html.wasm
var htmlWASM []byte

//go:embed queries/html/highlights.scm
var htmlQuery []byte

//go:embed grammars/rust.wasm
var rustWASM []byte

//go:embed queries/rust/highlights.scm
var rustQuery []byte

//go:embed grammars/json.wasm
var jsonWASM []byte

//go:embed queries/json/highlights.scm
var jsonQuery []byte

//go:embed grammars/typescript.wasm
var typescriptWASM []byte

//go:embed queries/typescript/highlights.scm
var typescriptQuery []byte

//go:embed grammars/tsx.wasm
var tsxWASM []byte

//go:embed queries/tsx/highlights.scm
var tsxQuery []byte

//go:embed grammars/yaml.wasm
var yamlWASM []byte

//go:embed queries/yaml/highlights.scm
var yamlQuery []byte

//go:embed grammars/markdown.wasm
var markdownWASM []byte

//go:embed queries/markdown/highlights.scm
var markdownQuery []byte

// templ.wasm and gsx.wasm link runtime v0.25.10 (their grammars are ABI 15);
// the others link v0.24.7. See grammars/build.sh.
//
//go:embed grammars/templ.wasm
var templWASM []byte

//go:embed queries/templ/highlights.scm
var templQuery []byte

//go:embed grammars/gsx.wasm
var gsxWASM []byte

//go:embed queries/gsx/highlights.scm
var gsxQuery []byte

// registry maps grammar id -> embedded bundle.
var registry = map[string]bundle{
	"python":     {wasm: pythonWASM, query: pythonQuery},
	"go":         {wasm: goWASM, query: goQuery},
	"javascript": {wasm: javascriptWASM, query: javascriptQuery},
	"bash":       {wasm: bashWASM, query: bashQuery},
	"css":        {wasm: cssWASM, query: cssQuery},
	"html":       {wasm: htmlWASM, query: htmlQuery},
	"rust":       {wasm: rustWASM, query: rustQuery},
	"json":       {wasm: jsonWASM, query: jsonQuery},
	"typescript": {wasm: typescriptWASM, query: typescriptQuery},
	"tsx":        {wasm: tsxWASM, query: tsxQuery},
	"yaml":       {wasm: yamlWASM, query: yamlQuery},
	"markdown":   {wasm: markdownWASM, query: markdownQuery},
	"templ":      {wasm: templWASM, query: templQuery},
	"gsx":        {wasm: gsxWASM, query: gsxQuery},
}
