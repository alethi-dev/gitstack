; Highlight query for HTML.
;
; Derived from the official tree-sitter-html highlights.scm (MIT), reduced to a
; predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so all predicate-gated patterns are dropped here -- keeping them
; would over-fire. Bundled queries must be predicate-free.

; --- tags ---
(tag_name) @tag
(erroneous_end_tag_name) @tag

; --- attributes ---
(attribute_name) @attribute
(attribute_value) @string
(quoted_attribute_value) @string

; --- entities / text ---
(entity) @constant
(comment) @comment
(doctype) @keyword

; --- punctuation ---
[
  "<" ">" "</" "/>"
  "="
] @punctuation
