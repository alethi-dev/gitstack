// First-party ABI accessors compiled into every grammar module by build.sh.
//
// The Go engine (../engine.go) must read TSQueryMatch / TSQueryCapture data
// that ts_query_cursor_next_match writes into wasm linear memory. Instead of
// hand-mirroring the wasm32 struct layout in Go (hardcoded byte offsets that
// would silently corrupt if upstream ever repacked the structs), these tiny
// exported functions let the C compiler own the layout: the engine only ever
// passes opaque pointers back in and reads scalar results out.
//
// This file is NOT upstream grammar/runtime C — it is our own shim, vendored
// in-tree and linked into each <grammar>.wasm alongside the pinned upstream
// sources. Every function here must be listed as a -Wl,--export in build.sh.
#include <stdint.h>

#include "tree_sitter/api.h"

// gs_sizeof_query_match returns sizeof(TSQueryMatch): the scratch-buffer size
// the engine must malloc for ts_query_cursor_next_match's out-parameter.
uint32_t gs_sizeof_query_match(void) { return (uint32_t)sizeof(TSQueryMatch); }

// gs_sizeof_node returns sizeof(TSNode): the scratch-buffer size the engine
// must malloc for ts_tree_root_node's by-value return slot.
uint32_t gs_sizeof_node(void) { return (uint32_t)sizeof(TSNode); }

// gs_match_capture_count returns m->capture_count.
uint32_t gs_match_capture_count(const TSQueryMatch *m) {
  return (uint32_t)m->capture_count;
}

// gs_match_captures returns m->captures, the base of the capture array.
const TSQueryCapture *gs_match_captures(const TSQueryMatch *m) {
  return m->captures;
}

// gs_capture_index returns captures[i].index (the capture-name id used with
// ts_query_capture_name_for_id).
uint32_t gs_capture_index(const TSQueryCapture *captures, uint32_t i) {
  return captures[i].index;
}

// gs_capture_start_byte returns ts_node_start_byte(captures[i].node).
uint32_t gs_capture_start_byte(const TSQueryCapture *captures, uint32_t i) {
  return ts_node_start_byte(captures[i].node);
}

// gs_capture_end_byte returns ts_node_end_byte(captures[i].node).
uint32_t gs_capture_end_byte(const TSQueryCapture *captures, uint32_t i) {
  return ts_node_end_byte(captures[i].node);
}
