; Highlight query for JavaScript.
;
; Derived from the official tree-sitter-javascript highlights.scm (MIT), reduced
; to a predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so all predicate-gated patterns (builtin/constructor detection by
; name or case) are dropped here -- keeping them would over-fire. Bundled
; queries must be predicate-free.

; --- functions ---
(function_declaration
  name: (identifier) @function)
(function_expression
  name: (identifier) @function)
(method_definition
  name: (property_identifier) @function.method)
(generator_function_declaration
  name: (identifier) @function)
(variable_declarator
  name: (identifier) @function
  value: [(function_expression) (arrow_function)])
(call_expression
  function: (identifier) @function)
(call_expression
  function: (member_expression
    property: (property_identifier) @function.method))
(new_expression
  constructor: (identifier) @constructor)

; --- parameters ---
(formal_parameters
  (identifier) @variable.parameter)
(arrow_function
  parameter: (identifier) @variable.parameter)

; --- members / properties ---
(member_expression
  property: (property_identifier) @property)
(pair
  key: (property_identifier) @property)

; --- literals ---
[
  (string)
  (template_string)
] @string
(escape_sequence) @escape
(regex) @string.special
(number) @number
[
  (true)
  (false)
] @boolean
[
  (null)
  (undefined)
] @constant.builtin
(comment) @comment

; --- operators ---
[
  "-" "+" "*" "/" "%" "**"
  "=" "==" "===" "!=" "!==" "<" "<=" ">" ">="
  "&&" "||" "!" "??"
  "&" "|" "^" "~" "<<" ">>" ">>>"
  "=>" "..." "?"
  "++" "--"
] @operator

; --- keywords ---
[
  "async" "await" "break" "case" "catch" "class" "const" "continue"
  "debugger" "default" "delete" "do" "else" "export" "extends" "finally"
  "for" "from" "function" "get" "if" "import" "in" "instanceof" "let" "new"
  "of" "return" "set" "static" "switch" "throw" "try" "typeof" "var" "void"
  "while" "with" "yield"
] @keyword
