; Highlight query for CSS.
;
; Derived from the official tree-sitter-css highlights.scm (MIT), reduced to a
; predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so all predicate-gated patterns are dropped here -- keeping them
; would over-fire. Bundled queries must be predicate-free.

; --- selectors / tags ---
(tag_name) @tag
(nesting_selector) @tag
(universal_selector) @tag
(class_selector
  (class_name) @attribute)
(id_selector
  (id_name) @attribute)
(pseudo_class_selector
  (class_name) @attribute)
(pseudo_element_selector
  (tag_name) @attribute)

; --- properties ---
(property_name) @property
(attribute_name) @property

; --- functions / units ---
(function_name) @function
(unit) @type

; --- literals ---
(string_value) @string
(comment) @comment
(integer_value) @number
(float_value) @number
(color_value) @constant
(plain_value) @constant
[
  (important)
] @keyword

; --- at-rules ---
(at_keyword) @keyword
"@media" @keyword

; --- punctuation / operators ---
[
  ":" ";" ","
] @punctuation
