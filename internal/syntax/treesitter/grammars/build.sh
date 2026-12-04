#!/usr/bin/env bash
# Build one self-contained WASI reactor module per tree-sitter grammar by
# FETCHING pinned upstream C at build time (nothing is vendored in-tree).
#
# For each grammar we statically link the tree-sitter runtime + just that
# grammar (+ our first-party ./abi.c layout accessors) into a single small
# `<id>.wasm`. (Upstream malivvan/tree-sitter links
# ALL grammars into one ~26 MB ts.wasm; the engine here lazily compiles one
# module per language, so per-grammar modules keep the working set small.) The
# committed `<id>.wasm` are the build artifacts embedded via //go:embed in
# ../embed.go — only the bulky C leaves the repo, the .wasm stay.
#
# What it does, per grammar:
#   1. download the runtime tarball (pinned by tag) + the grammar tarball
#      (pinned by exact commit SHA) from codeload.github.com into a temp dir,
#   2. compile in place against the extracted upstream layout — each grammar's
#      `#include "tree_sitter/parser.h"` resolves natively from the grammar's
#      own `src/tree_sitter/` via `-I <grammar>/<subdir>`, the runtime's public
#      api.h via `-I lib/include`, and the runtime internals via `-I lib/src`.
#      No include-rewriting / source flattening is needed.
#   3. write ../grammars/<id>.wasm.
#
# Reproducible: every source is pinned by full commit SHA (runtime by tag, whose
# resolved commit is recorded in ../licenses/NOTICE.md), `-Oz`, debug stripped,
# identical export set. Rebuilding reproduces the same grammar versions, so the
# hand-authored highlight queries keep matching.
#
# Requires: bash, curl, tar, and zig (provides `zig cc`, a self-contained
# clang + lld + musl cross toolchain). No emcc / tree-sitter CLI needed.
# Provenance + exact SHAs: ../licenses/NOTICE.md. See ./BUILD.md.
#
# Usage:
#   ./build.sh           # rebuild all 14 grammars
#   ./build.sh python    # rebuild one
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# ---------------------------------------------------------------------------
# Pinned runtime: tree-sitter/tree-sitter @ v0.24.7 by default. lib/src/lib.c
# is the single-TU amalgamation; lib/include holds tree_sitter/api.h; lib/src
# holds the internal headers. Resolved commits recorded in
# ../licenses/NOTICE.md.
#
# Every module links its own copy of the runtime, so a grammar generated for a
# newer ABI names a newer runtime in its manifest line (see below) without
# moving the others. v0.24.7 reads LANGUAGE_VERSION 13-14; v0.25.10 reads 13-15.
# ---------------------------------------------------------------------------
RUNTIME_OWNER="tree-sitter"
RUNTIME_REPO="tree-sitter"
RUNTIME_REF="v0.24.7"

# All 14 grammar ids, in a stable build order.
GRAMMAR_IDS="python go javascript bash css html rust json typescript tsx yaml markdown templ gsx"

# ---------------------------------------------------------------------------
# Grammar manifest. manifest_for <id> echoes:
#   "<owner>/<repo>|<commit-sha>|<src-subdir>|<symbol>[|<runtime-ref>]"
# <src-subdir> is relative to the extracted repo root (the dir holding
# parser.c / scanner.c / tree_sitter/). <symbol> is the exported entrypoint
# (tree_sitter_<symbol>); it differs from the id only where noted.
# <runtime-ref> overrides RUNTIME_REF for that grammar.
#
# A case statement (not a bash-4 associative array) so this runs on the stock
# macOS /usr/bin/env bash (3.2) as well as Linux bash 4+.
#
# Per-grammar quirks handled below in build_one:
#   - typescript/tsx: scanner.c does #include "../../common/scanner.h"; that
#     shared header is fetched as part of the same repo tarball and resolves
#     natively via the relative path (we compile in the extracted tree).
#   - yaml: scanner.c #includes its schema via _file(YAML_SCHEMA) (defaults to
#     `core` -> src/schema.core.c, fetched in the tarball, #included not
#     separately compiled). It calls assert() without #include <assert.h> at
#     this pin, so we prepend that include after fetch.
#   - html: scanner.c #includes a grammar-local "tag.h" living in src/; resolves
#     via -I <grammar>/src.
#   - go/json: parser-only (no scanner.c).
#   - markdown: split grammar; we build only the BLOCK grammar
#     (tree-sitter-markdown/src), exporting tree_sitter_markdown.
#   - templ/gsx: generated for ABI 15, so they link runtime v0.25.10. gsx
#     lives in the go-tui repo under editor/tree-sitter-gsx; parser-only.
# ---------------------------------------------------------------------------
manifest_for() {
  case "$1" in
    python)     echo "tree-sitter/tree-sitter-python|bffb65a8cfe4e46290331dfef0dbf0ef3679de11|src|python" ;;
    go)         echo "tree-sitter/tree-sitter-go|7cb21a65af6cc8e5c6742b9dba42881ea1158475|src|go" ;;
    javascript) echo "tree-sitter/tree-sitter-javascript|3a837b6f3658ca3618f2022f8707e29739c91364|src|javascript" ;;
    bash)       echo "tree-sitter/tree-sitter-bash|487734f87fd87118028a65a4599352fa99c9cde8|src|bash" ;;
    css)        echo "tree-sitter/tree-sitter-css|c0d581e32d183a536731ed6c3a72758b27e20411|src|css" ;;
    html)       echo "tree-sitter/tree-sitter-html|5a5ca8551a179998360b4a4ca2c0f366a35acc03|src|html" ;;
    rust)       echo "tree-sitter/tree-sitter-rust|cad8a206f2e4194676b9699f26f6560d07130d3f|src|rust" ;;
    json)       echo "tree-sitter/tree-sitter-json|001c28d7a29832b06b0e831ec77845553c89b56d|src|json" ;;
    typescript) echo "tree-sitter/tree-sitter-typescript|75b3874edb2dc714fb1fd77a32013d0f8699989f|typescript/src|typescript" ;;
    tsx)        echo "tree-sitter/tree-sitter-typescript|75b3874edb2dc714fb1fd77a32013d0f8699989f|tsx/src|tsx" ;;
    yaml)       echo "tree-sitter-grammars/tree-sitter-yaml|b733d3f5f5005890f324333dd57e1f0badec5c87|src|yaml" ;;
    markdown)   echo "tree-sitter-grammars/tree-sitter-markdown|1c8dea73bc0c996d92dd9ebc30dd388716b1c5db|tree-sitter-markdown/src|markdown" ;;
    templ)      echo "vrischmann/tree-sitter-templ|a9f01903f715432c289065fd608806f53523ec3e|src|templ|v0.25.10" ;;
    gsx)        echo "grindlemire/go-tui|e8e00c2deebc167579757bb0b682b2e43554c1ed|editor/tree-sitter-gsx/src|gsx|v0.25.10" ;;
    *)          return 1 ;;
  esac
}

# zig writes to a global cache outside the repo; keep it sandbox-friendly.
: "${ZIG_GLOBAL_CACHE_DIR:=${TMPDIR:-/tmp}/zig-cache}"
: "${ZIG_LOCAL_CACHE_DIR:=$ZIG_GLOBAL_CACHE_DIR}"
export ZIG_GLOBAL_CACHE_DIR ZIG_LOCAL_CACHE_DIR

# Shared work dir for this run; each runtime ref is fetched once and cached
# here (fetch_tarball keys its dest by ref).
WORK="$(mktemp -d "${TMPDIR:-/tmp}/ts-build.XXXXXX")"
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT

# fetch_tarball <owner> <repo> <ref> -> echoes extracted dir path
fetch_tarball() {
  local owner="$1" repo="$2" ref="$3"
  local dest="$WORK/${repo}@${ref}"
  if [[ -d "$dest" ]]; then echo "$dest"; return; fi
  mkdir -p "$dest"
  curl -fsSL "https://codeload.github.com/${owner}/${repo}/tar.gz/${ref}" \
    | tar -xz -C "$dest" --strip-components=1
  echo "$dest"
}

# runtime_dir <ref> -> echoes the extracted runtime dir for that ref.
runtime_dir() {
  local ref="$1"
  if [[ ! -d "$WORK/${RUNTIME_REPO}@${ref}" ]]; then
    echo "fetching runtime ${RUNTIME_OWNER}/${RUNTIME_REPO}@${ref} ..." >&2
  fi
  fetch_tarball "$RUNTIME_OWNER" "$RUNTIME_REPO" "$ref"
}

build_one() {
  local id="$1"
  local spec
  if ! spec="$(manifest_for "$id")"; then
    echo "unknown grammar: $id" >&2
    echo "known: $GRAMMAR_IDS" >&2
    return 1
  fi
  local runtime_ref=""
  IFS='|' read -r repospec sha subdir symbol runtime_ref <<<"$spec"
  local owner="${repospec%%/*}" repo="${repospec##*/}"

  local RUNTIME_DIR; RUNTIME_DIR="$(runtime_dir "${runtime_ref:-$RUNTIME_REF}")"
  echo "fetching grammar ${owner}/${repo}@${sha} (${id}) ..." >&2
  local gdir; gdir="$(fetch_tarball "$owner" "$repo" "$sha")"
  local src="$gdir/$subdir"

  # Per-grammar patch: yaml's scanner calls assert() but omits the header.
  if [[ "$id" == "yaml" ]]; then
    if ! grep -q '#include <assert.h>' "$src/scanner.c"; then
      printf '#include <assert.h>\n%s' "$(cat "$src/scanner.c")" >"$src/scanner.c.patched"
      mv "$src/scanner.c.patched" "$src/scanner.c"
    fi
  fi

  # Grammars without an external scanner only ship parser.c.
  local scanner=()
  if [[ -f "$src/scanner.c" ]]; then
    scanner=("$src/scanner.c")
  fi

  local out="$HERE/${id}.wasm"
  zig cc \
    --target=wasm32-wasi-musl -mexec-model=reactor \
    -I "$RUNTIME_DIR/lib/src" \
    -I "$RUNTIME_DIR/lib/include" \
    -I "$src" \
    "$RUNTIME_DIR/lib/src/lib.c" \
    "$HERE/abi.c" \
    "$src/parser.c" \
    ${scanner[@]+"${scanner[@]}"} \
    -o "$out" \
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
    -Wl,--export="tree_sitter_${symbol}"

  echo "built $out ($(du -h "$out" | cut -f1))"
}

main() {
  if [[ $# -gt 0 ]]; then
    build_one "$1"
    return
  fi
  # No args: rebuild all, in a stable order.
  for id in $GRAMMAR_IDS; do
    build_one "$id"
  done
}

main "$@"
