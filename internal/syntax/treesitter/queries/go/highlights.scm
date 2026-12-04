; Highlight query for Go.
;
; Derived from the official tree-sitter-go highlights.scm (MIT), reduced to a
; predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so all predicate-gated patterns (builtin funcs/types, constant
; detection by case) are dropped here -- keeping them would over-fire. Bundled
; queries must be predicate-free.

; --- functions ---
(function_declaration
  name: (identifier) @function)
(method_declaration
  name: (field_identifier) @function.method)
(call_expression
  function: (identifier) @function)
(call_expression
  function: (selector_expression
    field: (field_identifier) @function.method))

; --- parameters ---
(parameter_declaration
  name: (identifier) @variable.parameter)
(variadic_parameter_declaration
  name: (identifier) @variable.parameter)

; --- types ---
(type_identifier) @type
(field_identifier) @property

(package_identifier) @variable

; --- literals ---
[
  (interpreted_string_literal)
  (raw_string_literal)
  (rune_literal)
] @string
(escape_sequence) @escape
[
  (int_literal)
  (float_literal)
  (imaginary_literal)
] @number
[
  (true)
  (false)
  (nil)
  (iota)
] @constant.builtin
(comment) @comment

; --- operators ---
[
  "+" "-" "*" "/" "%"
  "&" "|" "^" "<<" ">>" "&^"
  "=" ":=" "==" "!=" "<" "<=" ">" ">="
  "&&" "||" "!"
  "<-" "..." "++" "--"
] @operator

; --- keywords ---
[
  "break" "case" "chan" "const" "continue" "default" "defer" "else"
  "fallthrough" "for" "func" "go" "goto" "if" "import" "interface" "map"
  "package" "range" "return" "select" "struct" "switch" "type" "var"
] @keyword
