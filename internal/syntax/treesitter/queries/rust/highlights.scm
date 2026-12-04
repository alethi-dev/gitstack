; Highlight query for Rust.
;
; Derived from the official tree-sitter-rust highlights.scm (MIT), reduced to a
; predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so all predicate-gated patterns (builtin types, constant/type
; detection by case, macro names) are dropped here -- keeping them would
; over-fire. Bundled queries must be predicate-free.

; --- functions ---
(function_item
  name: (identifier) @function)
(function_signature_item
  name: (identifier) @function)
(call_expression
  function: (identifier) @function)
(call_expression
  function: (field_expression
    field: (field_identifier) @function.method))
(call_expression
  function: (scoped_identifier
    name: (identifier) @function))
(macro_invocation
  macro: (identifier) @function.macro)

; --- parameters ---
(parameter
  pattern: (identifier) @variable.parameter)

; --- types ---
(type_identifier) @type
(primitive_type) @type.builtin
(field_identifier) @property

; --- literals ---
[
  (string_literal)
  (raw_string_literal)
  (char_literal)
] @string
(escape_sequence) @escape
[
  (integer_literal)
  (float_literal)
] @number
(boolean_literal) @boolean
(line_comment) @comment
(block_comment) @comment

; --- operators ---
[
  "+" "-" "*" "/" "%"
  "&" "|" "^" "<<" ">>"
  "=" "==" "!=" "<" "<=" ">" ">="
  "&&" "||" "!"
  "+=" "-=" "*=" "/=" "%=" "&=" "|=" "^=" "<<=" ">>="
  "=>" "->" ".." "..=" "?"
] @operator

; --- keywords ---
[
  "as" "async" "await" "break" "const" "continue" "dyn" "else" "enum"
  "extern" "fn" "for" "if" "impl" "in" "let" "loop" "match" "mod" "move"
  "pub" "ref" "return" "static" "struct" "trait" "type" "union"
  "unsafe" "use" "where" "while"
  (crate)
  (self)
  (super)
] @keyword
