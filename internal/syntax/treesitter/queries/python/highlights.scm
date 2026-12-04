; Highlight query for Python.
;
; Derived from the official tree-sitter-python highlights.scm (v0.23.6, MIT),
; reduced to a predicate-free subset. Two deliberate changes:
;   1. Predicate-gated patterns (#match? for builtins/constants/constructors)
;      are dropped. The engine does not evaluate (#match?)/(#eq?) predicates, so
;      keeping them would over-fire. Bundled queries must be predicate-free.
;   2. Explicit @variable.parameter captures are added (typed params, default
;      params, plain params) so parameters are captured distinctly from other
;      identifiers.

; --- parameters (added for the spike) ---
(parameters
  (identifier) @variable.parameter)
(typed_parameter
  (identifier) @variable.parameter)
(default_parameter
  name: (identifier) @variable.parameter)
(typed_default_parameter
  name: (identifier) @variable.parameter)
(lambda_parameters
  (identifier) @variable.parameter)

; --- function definitions and calls ---
(function_definition
  name: (identifier) @function)

(call
  function: (attribute attribute: (identifier) @function.method))
(call
  function: (identifier) @function)

(decorator
  (identifier) @function)

; --- types and properties ---
(type (identifier) @type)
(attribute attribute: (identifier) @property)

; --- literals ---
[
  (none)
  (true)
  (false)
] @constant.builtin

[
  (integer)
  (float)
] @number

(comment) @comment
(string) @string
(escape_sequence) @escape

; --- operators ---
[
  "-" "+" "*" "/" "//" "%" "**"
  "=" "==" "!=" "<" "<=" ">" ">=" ":="
  "->" "@="
  "and" "or" "not" "in" "is"
] @operator

; --- keywords ---
[
  "as" "assert" "async" "await" "break" "class" "continue" "def" "del"
  "elif" "else" "except" "finally" "for" "from" "global" "if" "import"
  "lambda" "nonlocal" "pass" "raise" "return" "try" "while" "with" "yield"
  "match" "case"
] @keyword
