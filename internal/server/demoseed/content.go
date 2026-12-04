// Package demoseed materializes the immutable demo namespace in-process:
// the demo user's repositories (demo/acme-pay, the one the product tours
// walk, plus demo/acme-web and demo/acme-infra), the Acme team who work in
// them, and enough history, open stacks, reviews, CI checks and issues that
// every page a visitor opens looks like a team uses it. Seed is
// idempotent: a repo that already exists is left alone.
package demoseed

import (
	"fmt"
	"strings"
)

// Fixed identity constants for the demo namespace and its tour repo.
const (
	Namespace  = "demo"
	Name       = "acme-pay"
	Branch     = "add-auth"
	BaseBranch = "main"

	// AuthorULID is the ULID for the demo owner "demo". Must be a valid 26-char
	// Crockford base32 string.
	AuthorULID   = "01HACMEACMEACMEACMEACME000"
	AuthorHandle = "demo"

	// ReviewerULID is the ULID for the demo reviewer, Robin.
	ReviewerULID   = "01HREV00000000000000000000"
	ReviewerHandle = "robin-acme"
)

// IsDemoNamespace reports whether ns is the demo user's namespace. Its home
// is the demo user's dashboard, shown to every visitor (the product tour
// starts there).
func IsDemoNamespace(ns string) bool {
	return ns == Namespace
}

// IsDemoAccount reports whether the user userULID, whose namespace is ns,
// is the seeded demo account: the demo namespace held by the account the
// seed made (AuthorULID). A real user who took the handle "demo" on a
// server that never ran the seed is not, so their home is never shown to
// everyone as the demo's is.
func IsDemoAccount(ns, userULID string) bool {
	return IsDemoNamespace(ns) && userULID == AuthorULID
}

// IsDemo reports whether ns/name is one of the seeded demo repositories
// (every repo in the demo namespace). Their pages are read-only for
// everyone: review actions (LGTM/land/abandon) render as inert
// placeholders, and signed-out visitors may search them.
func IsDemo(ns, name string) bool {
	return ns == Namespace && name != ""
}

// person is one member of the demo's Acme team. Teammates' handles carry
// an "-acme" suffix so they are unlikely to be a real GitHub login, which
// a seeded account would keep from signing up.
type person struct {
	ULID   string
	Handle string
	Name   string
}

// email is the person's git identity.
func (p person) email() string { return p.Handle + "@acme.example" }

// teammateULID is the nth teammate's fixed ULID.
func teammateULID(n int) string { return fmt.Sprintf("01HTEAMMATE%015d", n) }

// The demo user (the visitor's seat) and the Acme team.
var (
	demoUser = person{AuthorULID, AuthorHandle, "GitStack Demo"}
	robin    = person{ReviewerULID, ReviewerHandle, "Robin Okafor"}
	maya     = person{teammateULID(1), "maya-acme", "Maya Chen"}
	jun      = person{teammateULID(2), "jun-acme", "Jun Park"}
	priya    = person{teammateULID(3), "priya-acme", "Priya Raman"}
	theo     = person{teammateULID(4), "theo-acme", "Theo Lindqvist"}

	people = []person{demoUser, robin, maya, jun, priya, theo}
)

// landID is the nth land's fixed id, shared by the reviews it landed.
func landID(n int) string { return fmt.Sprintf("01HSEEDMERGE%014d", n) }

// src is a seeded file's contents: Go raw strings cannot hold a backquote,
// so the demo's sources spell it ´ and src puts the backquote back.
func src(s string) string { return strings.ReplaceAll(s, "´", "`") }

// repos are the demo namespace's repositories, seeded in this order.
var repos = []repoSpec{acmePay, acmeWeb, acmeInfra}
