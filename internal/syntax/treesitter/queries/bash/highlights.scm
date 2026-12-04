; Highlight query for Bash / shell.
;
; Derived from the official tree-sitter-bash highlights.scm (MIT), reduced to a
; predicate-free subset. The engine does not evaluate (#match?)/(#eq?)
; predicates, so all predicate-gated patterns (builtin command names) are
; dropped here -- keeping them would over-fire. Bundled queries must be
; predicate-free.

; --- functions ---
(function_definition
  name: (word) @function)

(command_name
  (word) @function)

; --- variables ---
(variable_name) @variable
(variable_assignment
  name: (variable_name) @variable)
(simple_expansion
  (variable_name) @variable)
(expansion
  (variable_name) @variable)
[
  "$" "${" "}"
] @punctuation

; --- literals ---
[
  (string)
  (raw_string)
  (ansi_c_string)
  (heredoc_body)
  (heredoc_start)
] @string
(comment) @comment
[
  (number)
] @number

; --- operators ---
[
  "=" "+=" "=~"
  "&&" "||" "!"
  "|" "|&"
] @operator

; --- keywords ---
[
  "if" "then" "else" "elif" "fi"
  "case" "esac" "in"
  "for" "while" "until" "do" "done"
  "function"
  "select"
] @keyword
