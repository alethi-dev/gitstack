; Highlight query for Markdown (block grammar).
;
; Hand-authored against the tree-sitter-markdown BLOCK grammar (v0.3.2, MIT)
; node names, modelled on the upstream highlights.scm. This is ONLY the block
; grammar; inline emphasis/links/code-spans come from the separate
; tree-sitter-markdown-inline grammar (a deliberate follow-up, not bundled yet),
; so the captures here are intentionally coarse: structural markers and code.
;
; The upstream query uses @text.* / @punctuation.special captures our class map
; does not recognise, so they are remapped to the structural classes we DO
; understand. Predicate-free (the engine does not evaluate predicates).

; --- heading markers ---
[
  (atx_h1_marker)
  (atx_h2_marker)
  (atx_h3_marker)
  (atx_h4_marker)
  (atx_h5_marker)
  (atx_h6_marker)
  (setext_h1_underline)
  (setext_h2_underline)
] @punctuation

; --- list / block markers ---
[
  (list_marker_plus)
  (list_marker_minus)
  (list_marker_star)
  (list_marker_dot)
  (list_marker_parenthesis)
  (thematic_break)
  (block_quote_marker)
  (block_continuation)
  (fenced_code_block_delimiter)
] @punctuation

; --- code blocks ---
[
  (indented_code_block)
  (code_fence_content)
] @string

; --- fenced-code info string / language tag ---
[
  (info_string)
  (language)
] @attribute

; --- link targets ---
(link_destination) @string
(link_label) @property
(link_title) @string

; --- escapes ---
(backslash_escape) @escape
