// Package aggregate owns the GET /reviews/{id} aggregate-build logic and
// every type that appears in the response. Both the JSON handler
// (internal/server/httpapi/reviews_get.go) and the templ-rendered UI
// (ui/server) import this package.
//
// Concretely: `GetReview` resolves the per-review snapshot (review meta +
// patchsets + comments + lgtms + re-reviews + manifest + capabilities +
// per-comment body_html via internal/server/render/markdown) and returns
// it alongside the ETag string and a typed error the handler can map to an
// HTTP code.
package aggregate
