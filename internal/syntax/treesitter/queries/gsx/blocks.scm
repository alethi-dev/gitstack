; Block query for context expansion (predicate-free, engine.go requirement):
; every capture is a semantic block whose boundary "expand to enclosing
; block" may reveal. Smallest capture containing the anchor line wins. Go
; inside function bodies is opaque to this grammar, so func literals there
; are not blocks.
(component_declaration) @block
(function_declaration) @block
(type_struct_declaration) @block
(go_declaration) @block
