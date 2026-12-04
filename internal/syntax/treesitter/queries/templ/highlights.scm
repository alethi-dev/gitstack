; Highlight query for templ (https://templ.guide).
;
; The grammar (vrischmann/tree-sitter-templ, MIT) extends tree-sitter-go, so
; the Go section below is ../go/highlights.scm verbatim; keep the two in step.
; The templ section is derived from the grammar's own highlights.scm, reduced
; to a predicate-free subset and adjusted for this engine, where the narrowest
; capture wins and equal-width ties go to the earlier pattern:
;   - tag brackets and attribute "=" are matched here, before the Go operator
;     list, so "<" ">" "=" read as markup punctuation, not operators;
;   - "templ" "css" "script" are keywords only in their declarations, so a
;     <script> or <style> tag name stays a tag;
;   - element text and whole { } expressions are left unclassed (upstream
;     colors them as strings and methods, which floods a template).

; ============================== templ ==============================

; --- tags ---
(tag_start ["<" ">"] @punctuation)
(tag_end ["</" ">"] @punctuation)
(self_closing_tag ["<" "/>"] @punctuation)
(void_element ["<" ">"] @punctuation)
(style_tag_start ["<" ">"] @punctuation)
(style_tag_end ["</" ">"] @punctuation)
(self_closing_style_tag ["<" "/>"] @punctuation)
(element_identifier) @tag
[
  (style_tag_start)
  (style_tag_end)
  (self_closing_style_tag)
  (script_tag_start)
  (script_tag_end)
  (self_closing_script_tag)
] @tag
(doctype) @keyword
(element_comment) @comment

; --- attributes ---
(attribute ["=" "?="] @punctuation)
(attribute_name) @attribute
(attribute_value) @string
(quoted_attribute_value) @string

; --- embedded Go ---
(expression ["{" "}"] @punctuation)
(component_render ["{!" "}"] @punctuation)
(component_children_expression ["{" "}"] @punctuation)
(component_children_expression "children..." @keyword)
(spread_attributes ["{" "..." "}"] @punctuation)

; --- components ---
(component_declaration "templ" @keyword)
(component_identifier) @function
(component_import "@" @operator)

; --- css and script declarations ---
(css_declaration "css" @keyword)
(css_identifier) @function
(css_property_name) @property
(css_property_value) @string
(script_declaration "script" @keyword)
(script_identifier) @function

; =============================== Go ================================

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
