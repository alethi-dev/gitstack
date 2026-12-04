package views

import "context"

// A console page's crawler- and share-facing head (pageHead): the canonical
// URL with Open Graph and X card tags on every page the page wrapper
// stamps, plus a description on the pages worth indexing (the demo
// namespace, repo homes, reviews), which their handlers add. Link previews
// in chat apps read the same tags.

// PageURL is a page's canonical address: the deployment's public origin
// and the request path, query left off, so filter and view variants
// (?base=, ?tour=, ?branch=) name one page.
type PageURL struct {
	Origin string // "https://gitstack.sh"
	Path   string // "/demo/acme-pay", already escaped
}

type pageURLCtxKey struct{}

// WithPageURL returns a ctx carrying the page's canonical address.
func WithPageURL(ctx context.Context, u PageURL) context.Context {
	return context.WithValue(ctx, pageURLCtxKey{}, u)
}

func pageURLFrom(ctx context.Context) (PageURL, bool) {
	u, ok := ctx.Value(pageURLCtxKey{}).(PageURL)
	return u, ok && u.Origin != ""
}

type pageDescriptionCtxKey struct{}

// WithPageDescription returns a ctx carrying the page's meta description,
// the summary search results and link previews show.
func WithPageDescription(ctx context.Context, description string) context.Context {
	return context.WithValue(ctx, pageDescriptionCtxKey{}, description)
}

func pageDescriptionFrom(ctx context.Context) string {
	d, _ := ctx.Value(pageDescriptionCtxKey{}).(string)
	return d
}

type pageImageCtxKey struct{}

// WithPageImage returns a ctx carrying the page's share card (og:image and
// twitter:image): a path on the page's origin, query included, for a
// 1200x630 image. The page wrapper stamps the console card and a page with
// a card of its own replaces it; a page with none renders no image tags.
func WithPageImage(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, pageImageCtxKey{}, path)
}

// pageImageURL is the page's share card on origin, "" for none.
func pageImageURL(ctx context.Context, origin string) string {
	if p, _ := ctx.Value(pageImageCtxKey{}).(string); p != "" {
		return origin + p
	}
	return ""
}

type shareCampaignCtxKey struct{}

// WithShareCampaign returns a ctx carrying the request's utm_* campaign
// tags as an encoded query ("" for none). og:url keeps them, while the
// canonical link stays clean: LinkedIn records a shared link's og:url as
// the card's link, so a card for a tagged URL would otherwise send its
// clicks in untagged.
func WithShareCampaign(ctx context.Context, query string) context.Context {
	return context.WithValue(ctx, shareCampaignCtxKey{}, query)
}

// shareURL is canonical with the request's campaign tags appended, or
// canonical itself for an untagged request.
func shareURL(ctx context.Context, canonical string) string {
	if q, _ := ctx.Value(shareCampaignCtxKey{}).(string); q != "" {
		return canonical + "?" + q
	}
	return canonical
}
