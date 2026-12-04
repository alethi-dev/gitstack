; Highlight query for TypeScript.
;
; Hand-authored against the tree-sitter-typescript node names, modelled on the
; official tree-sitter-javascript/typescript highlights.scm (MIT). The grammar
; extends JavaScript, so the function/literal/keyword patterns mirror our
; javascript query; the type and parameter patterns are TypeScript-specific.
;
; Predicate-free: the engine does not evaluate (#match?)/(#eq?) predicates, so
; predicate-gated patterns (builtin detection, PascalCase-as-type) are dropped.
; Bundled queries must be predicate-free.

; --- types ---
(type_identifier) @type
(predefined_type) @type.builtin

; --- functions ---
(function_declaration
  name: (identifier) @function)
(function_signature
  name: (identifier) @function)
(method_definition
  name: (property_identifier) @function.method)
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
(required_parameter
  pattern: (identifier) @variable.parameter)
(optional_parameter
  pattern: (identifier) @variable.parameter)

; --- members / properties ---
(member_expression
  property: (property_identifier) @property)
(property_signature
  name: (property_identifier) @property)
(public_field_definition
  name: (property_identifier) @property)
(pair
  key: (property_identifier) @property)

; --- literals ---
[
  (string)
  (template_string)
] @string
(escape_sequence) @escape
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
  "abstract" "as" "async" "await" "break" "case" "catch" "class" "const"
  "continue" "debugger" "declare" "default" "delete" "do" "else" "enum"
  "export" "extends" "finally" "for" "from" "function" "get" "if"
  "implements" "import" "in" "instanceof" "interface" "keyof" "let"
  "namespace" "new" "of" "override" "private" "protected" "public" "readonly"
  "return" "satisfies" "set" "static" "switch" "throw" "try" "type" "typeof"
  "var" "void" "while" "with" "yield"
] @keyword
