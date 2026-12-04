package db

// TextList is a list of strings a query takes as one parameter: a JSON
// array, which the query reads with json_array_elements_text (sqlc.yaml
// maps the json type to it). A []string converts to it with no cast. The
// driver (pgx) sends it as JSON; nil is sent as SQL NULL, which matches
// nothing, like an empty list.
type TextList []string
