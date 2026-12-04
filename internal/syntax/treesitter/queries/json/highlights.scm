; Highlight query for JSON.
;
; Derived from the official tree-sitter-json highlights.scm (MIT), reduced to a
; predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so bundled queries must be predicate-free. Object keys are
; captured distinctly (@string.special) but collapse to ts-string under our
; class map.

(pair
  key: (string) @string.special)

(string) @string
(escape_sequence) @escape

(number) @number

[
  (null)
  (true)
  (false)
] @constant.builtin

(comment) @comment
