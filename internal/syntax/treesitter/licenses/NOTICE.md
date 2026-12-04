# Third-party notices — bundled tree-sitter runtime, grammars, and queries

This package embeds C sources compiled to WebAssembly (`../grammars/*.wasm`)
and tree-sitter highlight queries (`../queries/`). All third-party material is
MIT-licensed. The full MIT license text is reproduced at the end of this file.

## How the C is obtained

The `../grammars/*.wasm` modules are the only build artifacts kept in the repo.
**The C they are compiled from is NOT vendored in-tree.** `../grammars/build.sh`
fetches the tree-sitter runtime and each grammar from their upstream GitHub
repos at build time, pinned by exact commit SHA (the runtime by tag), compiles
them with `zig cc`, and writes `../grammars/<id>.wasm`. See
`../grammars/BUILD.md` for the recipe and the fetch flow.

This section records the exact upstream pins so a rebuild is reproducible and
provenance is traceable. Each pin is fetched verbatim from upstream; the only
build-time modification to any source is a one-line `#include <assert.h>`
prepended to the yaml scanner (noted below).

## Provenance — runtime

### tree-sitter runtime

- Upstream: https://github.com/tree-sitter/tree-sitter (MIT,
  Copyright (c) 2018-2024 Max Brunsfeld).
- Pin: tag **v0.24.7**, commit `5e8760bf462ce7b19b3d2396d5b7860f3906a297`.
- Version: `TREE_SITTER_LANGUAGE_VERSION` 14 (min compatible 13).
- `lib/src/lib.c` is the single-translation-unit amalgamation that `#include`s
  the other runtime `.c` files; this is upstream's own amalgamation pattern.
  `build.sh` adds `lib/src` and `lib/include` to the include path so each
  grammar's `#include "tree_sitter/parser.h"` and the runtime's
  `#include "tree_sitter/api.h"` resolve natively.
- Second pin, for the templ and gsx modules only: tag **v0.25.10**, commit
  `da6fe9beb4f7f67beb75914ca8e0d48ae48d6406`
  (`TREE_SITTER_LANGUAGE_VERSION` 15, min compatible 13). Each module links its
  own runtime copy, so those two grammars, generated at ABI 15, link this one
  while the others stay on v0.24.7.

## Provenance — grammars

The first 12 grammars below emit `LANGUAGE_VERSION 14`, matching the v0.24.7
runtime ABI; templ and gsx emit `LANGUAGE_VERSION 15` and link v0.25.10.
Each `<id>.wasm` is the runtime statically linked with just that grammar's
`parser.c` (+ `scanner.c` where present).

### Python grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-python (MIT,
  Copyright (c) 2016 Max Brunsfeld).
- Pin: tag **v0.23.6**, commit `bffb65a8cfe4e46290331dfef0dbf0ef3679de11`
  (`src/`: parser.c, scanner.c).

### Go grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-go (MIT).
- Pin: commit `7cb21a65af6cc8e5c6742b9dba42881ea1158475` (`src/`: parser.c).
- Parser-only (no external scanner). Exports `tree_sitter_go`.

### JavaScript grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-javascript (MIT).
- Pin: commit `3a837b6f3658ca3618f2022f8707e29739c91364`
  (`src/`: parser.c, scanner.c).

### Bash grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-bash (MIT).
- Pin: commit `487734f87fd87118028a65a4599352fa99c9cde8`
  (`src/`: parser.c, scanner.c).

### CSS grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-css (MIT).
- Pin: commit `c0d581e32d183a536731ed6c3a72758b27e20411`
  (`src/`: parser.c, scanner.c).

### HTML grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-html (MIT).
- Pin: commit `5a5ca8551a179998360b4a4ca2c0f366a35acc03`
  (`src/`: parser.c, scanner.c, tag.h). `tag.h` is a grammar-local header the
  scanner `#include`s; it resolves via the grammar's own `src/` include dir.

### Rust grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-rust (MIT).
- Pin: commit `cad8a206f2e4194676b9699f26f6560d07130d3f`
  (`src/`: parser.c, scanner.c).

### JSON grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-json (MIT,
  Copyright (c) 2014 Max Brunsfeld).
- Pin: commit `001c28d7a29832b06b0e831ec77845553c89b56d` (`src/`: parser.c).
- Parser-only (no external scanner).

### TypeScript grammar

- Upstream: https://github.com/tree-sitter/tree-sitter-typescript, dir
  `typescript/src/` (MIT, Copyright (c) 2017 Max Brunsfeld).
- Pin: commit `75b3874edb2dc714fb1fd77a32013d0f8699989f`
  (`typescript/src/`: parser.c, scanner.c).
- The scanner `#include "../../common/scanner.h"`; that shared header is part of
  the same repo tarball and resolves via its relative path (we compile in the
  extracted tree — no flattening or include rewriting).

### TSX grammar

- Upstream: same repo as TypeScript, dir `tsx/src/` (MIT).
- Pin: commit `75b3874edb2dc714fb1fd77a32013d0f8699989f`
  (`tsx/src/`: parser.c, scanner.c).
- Same shared `common/scanner.h` as TypeScript.

### YAML grammar

- Upstream: https://github.com/tree-sitter-grammars/tree-sitter-yaml (MIT,
  Copyright (c) 2024 tree-sitter-grammars contributors; (c) 2019-2021 Ika).
- Pin: tag **v0.7.0**, commit `b733d3f5f5005890f324333dd57e1f0badec5c87`
  (`src/`: parser.c, scanner.c, schema.core.c).
- The repo's default-branch grammar is regenerated at `LANGUAGE_VERSION 15`
  (ABI 15), which our runtime (ABI 13-14) cannot compile or load; v0.7.0 is the
  newest tag still at ABI 14. The scanner `#include`s its schema source via a
  `_file(YAML_SCHEMA)` macro that defaults to `core`, so `src/schema.core.c` is
  `#include`d by `scanner.c` (not compiled separately). The scanner calls
  `assert()` but omits `#include <assert.h>` at this pin, so `build.sh` prepends
  that one line after fetching — the only modification made to any fetched
  source.

### Markdown grammar (block)

- Upstream: https://github.com/tree-sitter-grammars/tree-sitter-markdown, the
  BLOCK grammar at dir `tree-sitter-markdown/src/` (MIT, Copyright (c) 2021
  Matthias Deiml).
- Pin: tag **v0.3.2**, commit `1c8dea73bc0c996d92dd9ebc30dd388716b1c5db`
  (`tree-sitter-markdown/src/`: parser.c, scanner.c).
- This is a split grammar: only the block grammar (`tree_sitter_markdown`) is
  bundled. The inline grammar (`tree-sitter-markdown-inline`,
  `tree_sitter_markdown_inline`) that handles emphasis/links/code-spans is a
  deliberate follow-up and is NOT bundled, so the highlight captures are
  intentionally coarse (headings, list/block markers, code blocks). As with
  YAML, the default-branch grammar is ABI 15; v0.3.2 is the newest tag at ABI 14.

### templ grammar

- Upstream: https://github.com/vrischmann/tree-sitter-templ (MIT,
  Copyright (c) 2023 Vincent Rischmann).
- Pin: commit `a9f01903f715432c289065fd608806f53523ec3e`
  (`src/`: parser.c, scanner.c). Exports `tree_sitter_templ`.
- The grammar extends tree-sitter-go, so its parser carries Go's rules.

### gsx grammar

- Upstream: https://github.com/grindlemire/go-tui, dir
  `editor/tree-sitter-gsx/src/` (MIT, Copyright (c) 2026 Joel Holsteen).
- Pin: commit `e8e00c2deebc167579757bb0b682b2e43554c1ed`
  (`editor/tree-sitter-gsx/src/`: parser.c). Parser-only. Exports
  `tree_sitter_gsx`.

## Provenance — highlight queries

### `../queries/{templ,gsx}/highlights.scm`

- `templ` is our Go query plus a templ section derived from the grammar's
  `queries/templ/highlights.scm` (MIT); `gsx` is adapted from the grammar's
  `queries/highlights.scm` (MIT, already predicate-free). Both are
  predicate-free; see each file header for the changes. gsx hands its opaque
  Go regions to the Go grammar through `inject.*` captures (`../inject.go`).

### `../queries/{json,yaml,typescript,tsx,markdown}/highlights.scm`

- `json` and `yaml` are adapted from the upstream `highlights.scm` (already
  predicate-free); `typescript`/`tsx` are hand-authored against the grammar node
  names (modelled on the upstream JS/TS queries plus JSX patterns for tsx);
  `markdown` is hand-authored against the block grammar's coarse node names.
  Each is predicate-free (the engine does not evaluate query predicates) and
  uses only the capture names our class map understands; see each file header.

### `../queries/python/highlights.scm`

- Derived from the official `tree-sitter-python` `queries/highlights.scm`
  (v0.23.6, MIT). Two deliberate modifications (documented in the file header):
  1. Predicate-gated patterns (`#match?` for builtins/constants/constructors)
     are dropped — this engine does not evaluate query predicates, so keeping
     them would over-fire. Bundled queries must be predicate-free.
  2. Explicit `@variable.parameter` captures were added so parameters are
     classified distinctly.

### `../queries/{go,javascript,bash,css,html,rust}/highlights.scm`

- Our own work, hand-authored against each grammar's node names and modelled on
  the upstream `tree-sitter-<lang>` `highlights.scm` files (MIT). Each is a
  minimal, predicate-free subset (the engine does not evaluate query
  predicates); see each file's header for details.

## Build dependency (not redistributed)

The `*.wasm` are built with `zig cc` (the zig toolchain, MIT). zig is a build
tool only; nothing from it is embedded in or linked into the Go binary.

## MIT License

```
MIT License

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
