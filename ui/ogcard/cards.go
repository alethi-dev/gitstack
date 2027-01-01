package ogcard

import (
	"crypto/sha256"
	"fmt"

	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/sync/singleflight"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
)

// designRev names the card design. Bump it with any change to how a card
// looks, so every card's Version (and with it every og:image URL) changes
// and link-preview caches fetch the new one.
const designRev = "1"

// A card's content: what kind of page it is for and the line it shows.
type content struct {
	kind string // "repo", "ns" or "console"
	ns   string // repos and profiles only
	name string // repos only
	// tagline and iconVersion are a repo's (Repo); "" for none.
	tagline     string
	iconVersion string
}

func (c content) key() string {
	k := c.kind + "\x00" + c.ns + "\x00" + c.name
	if c.tagline != "" || c.iconVersion != "" {
		k += "\x00" + c.tagline + "\x00" + c.iconVersion
	}
	return k
}

// version is a short digest of everything a card's pixels depend on.
func (c content) version() string {
	sum := sha256.Sum256([]byte(designRev + "\x00" + c.key()))
	return fmt.Sprintf("%x", sum[:8])
}

// titles is the card's big line, as candidate lines in order: a repo's
// namespace and slash a step quieter than its name (the wordmark's
// "GITSTACK / DOCS" convention), then the name alone as the fallback when
// ns/name won't fit at the minimum size; a profile's handle in full white.
// The console card has no big line.
func (c content) titles() [][]run {
	switch c.kind {
	case "repo":
		return [][]run{
			{{c.ns, ink70}, {"/", ink38}, {c.name, ink95}},
			{{c.name, ink95}},
		}
	case "console":
		return nil
	}
	return [][]run{{{c.ns, ink95}}}
}

// Repo is what a repo's card shows: its name, and the tagline and icon its
// owners set.
type Repo struct {
	NS, Name string
	// Tagline is drawn under the name, wrapped; "" for none.
	Tagline string
	// IconVersion names the repo's icon (registry Repo.IconVersion), drawn
	// before the name; "" for none.
	IconVersion string
}

func (r Repo) content() content {
	return content{kind: "repo", ns: r.NS, name: r.Name, tagline: r.Tagline, iconVersion: r.IconVersion}
}

// RepoVersion is the version of the card for the repo page /ns/name: the
// og:image URL's ?v= and the card response's ETag. It changes whenever the
// card would, so a stale copy is never served under the current URL.
func RepoVersion(r Repo) string { return r.content().version() }

// NamespaceVersion is RepoVersion for the user or org page /handle.
func NamespaceVersion(handle string) string { return content{kind: "ns", ns: handle}.version() }

// ConsoleVersion is RepoVersion for the console card.
func ConsoleVersion() string { return content{kind: "console"}.version() }

// Card is a rendered card.
type Card struct {
	PNG     []byte
	Version string
}

// Cache renders cards and keeps the most recent ones, so crawlers that
// unfurl the same link from many chats cost one render. Renders run one
// at a time: each is tens of milliseconds of CPU, and a crawler sweeping
// many repos should queue rather than fan out across cores.
type Cache struct {
	cards *lru.Cache[string, Card]
	group singleflight.Group
	slot  chan struct{}
}

// NewCache returns a Cache holding up to size cards (a card is roughly
// 50-60 KB of PNG).
func NewCache(size int) *Cache {
	cards, err := lru.New[string, Card](size)
	if err != nil {
		panic(err) // only for size <= 0
	}
	gitcaches.Register(cards.Purge)
	return &Cache{cards: cards, slot: make(chan struct{}, 1)}
}

// Repo returns the card for the repo page /ns/name. icon returns the PNG
// that r.IconVersion names; it is called only when the card is drawn, and
// a card whose icon cannot be read is drawn without it.
func (c *Cache) Repo(r Repo, icon func() ([]byte, error)) (Card, error) {
	return c.get(r.content(), icon)
}

// Namespace returns the card for the user or org page /handle.
func (c *Cache) Namespace(handle string) (Card, error) {
	return c.get(content{kind: "ns", ns: handle}, nil)
}

// Console returns the card for console pages that have none of their own
// (a private repo's, settings, sign-in): the wordmark and the stack, with
// no big line, so a shared link names no repo and carries no tagline.
func (c *Cache) Console() (Card, error) { return c.get(content{kind: "console"}, nil) }

func (c *Cache) get(ct content, icon func() ([]byte, error)) (Card, error) {
	key := ct.key()
	if card, ok := c.cards.Get(key); ok {
		return card, nil
	}
	v, err, _ := c.group.Do(key, func() (any, error) {
		if card, ok := c.cards.Get(key); ok {
			return card, nil
		}
		c.slot <- struct{}{}
		defer func() { <-c.slot }()
		png, err := render(extras{tagline: ct.tagline, icon: loadIcon(ct.iconVersion, icon)}, ct.titles()...)
		if err != nil {
			return Card{}, err
		}
		card := Card{PNG: png, Version: ct.version()}
		c.cards.Add(key, card)
		return card, nil
	})
	if err != nil {
		return Card{}, err
	}
	return v.(Card), nil
}

// render draws one card as PNG, its big line the first of titles that fits
// (see fitTitle); with no titles, the card has no big line.
func render(ex extras, titles ...[]run) ([]byte, error) {
	r, err := shared()
	if err != nil {
		return nil, err
	}
	img, err := r.draw(ex, titles...)
	if err != nil {
		return nil, err
	}
	return encodePNG(img)
}
