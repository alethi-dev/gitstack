; Block query for context expansion (predicate-free, engine.go requirement):
; every capture is a semantic block whose boundary "expand to enclosing
; block" may reveal. Smallest capture containing the anchor line wins. The Go
; blocks are ../go/blocks.scm; the rest are templ's own declarations.
(function_declaration) @block
(method_declaration) @block
(func_literal) @block
(type_declaration) @block
(component_declaration) @block
(css_declaration) @block
(script_declaration) @block
