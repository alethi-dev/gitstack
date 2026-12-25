package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The homepage: views.HomePage, or views.HomeFactoryPage when an admin
// picks it (settings.Homepage). / is auth-aware: a signed-in viewer goes
// to their namespace page, everyone else gets the homepage. /marketing is
// the homepage for everyone, signed in or not (the billing settings link
// to its pricing). /logos once held the brand page; it was retired and
// the path kept serving the homepage, so old links still land somewhere.

// registerHomeRoutes mounts the homepage paths beside / (handleRoot,
// which registerSiteRoutes mounts on every server).
func (s *Server) registerHomeRoutes(r chi.Router) {
	r.Get("/marketing", s.sitePage(s.handleHomePage))
	r.Get("/logos", s.sitePage(s.handleHomePage))
}

// handleRoot serves /: the viewer's namespace page when signed in, else
// the homepage on the hosted service and the sign-in page on a self-host,
// which serves no site.
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if s.setupOpen(r) {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}
	if u, _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/"+url.PathEscape(u.Handle), http.StatusFound)
		return
	}
	if !s.opts.Hosted {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	s.sitePage(s.handleHomePage)(w, r)
}

// handleHomePage renders the homepage an admin picked for visitors.
// ?home= names either one, so a link to one keeps showing it; both carry
// the canonical URL /. Admins also get a switch between the two.
func (s *Server) handleHomePage(w http.ResponseWriter, r *http.Request) {
	live := s.opts.ServerSettings.HomepageShown()
	shown := live
	if q := r.URL.Query().Get("home"); q == settings.HomepageOriginal || q == settings.HomepageFactory {
		shown = q
	}
	var preview *views.HomePreview
	if u, _, ok := s.currentUser(r); ok && u.IsAdmin {
		preview = &views.HomePreview{Shown: shown, Live: live}
	}
	if shown == settings.HomepageFactory {
		s.writeHomeFactory(w, r, preview)
		return
	}
	reviewSrc, bootstrapSrc := s.widgetSrc("home-review"), s.bootstrapSrc()
	// One modulepreload list for both islands: the search island's own list
	// repeats the bootstrap and the chunks the two share.
	islands := s.siteIslands(false)
	islands.Preloads = nil
	writeSitePage(w, r, views.HomePage(views.HomePageData{
		Reviews:      homeReviews(),
		Pricing:      s.homePricing(),
		ReviewSrc:    reviewSrc,
		BootstrapSrc: bootstrapSrc,
		Preloads:     s.modulePreloads(bootstrapSrc, reviewSrc, islands.SearchSrc),
		Islands:      islands,
		Preview:      preview,
	}))
}

// writeHomeFactory renders the software factory homepage, whose only
// island is the site search.
func (s *Server) writeHomeFactory(w http.ResponseWriter, r *http.Request, preview *views.HomePreview) {
	islands := s.siteIslands(false)
	preloads := islands.Preloads
	islands.Preloads = nil
	writeSitePage(w, r, views.HomeFactoryPage(views.HomeFactoryData{
		Pricing:  s.homePricing(),
		Preloads: preloads,
		Islands:  islands,
		Preview:  preview,
	}))
}

// homePricing is the member caps the pricing section prints, read from the
// plans the server enforces, and whether the private repo trial is on.
// Members on private repos are the only limit pricing sells; repos and
// storage are fair use (see plans.Entitlements).
func (s *Server) homePricing() views.HomePricing {
	free, pro := plans.For(plans.TierFree), plans.For(plans.TierPro)
	return views.HomePricing{
		FreeMembers:  strconv.Itoa(free.MaxMembers),
		ProMembers:   strconv.Itoa(pro.MaxMembers),
		PrivateTrial: s.opts.ServerSettings.PrivateTrialOn(),
	}
}

// homeReviews is the demo stack the hero plays with, highlighted once.
var homeReviews = sync.OnceValue(func() []views.HomeReview {
	out := make([]views.HomeReview, len(homeDemoStack))
	for i, d := range homeDemoStack {
		r := d.review
		r.Lines = homeDiffLines(d.diff)
		out[i] = r
	}
	return out
})

// homeDiffLines parses a demo hunk, written as unified-diff text (" "
// context, "+" added, "-" removed), into numbered lines highlighted by the
// tree-sitter engine the review page uses. The old and new sides are
// highlighted as separate files, as the review page does with the two
// blobs, so each side parses as the Go it is.
func homeDiffLines(diff string) []views.HomeDiffLine {
	raw := strings.Split(diff, "\n")
	// mark is a line's diff marker; an empty line is blank context.
	mark := func(l string) (byte, string) {
		if l == "" {
			return ' ', ""
		}
		return l[0], l[1:]
	}
	var olds, news []string
	for _, l := range raw {
		m, text := mark(l)
		if m != '+' {
			olds = append(olds, text)
		}
		if m != '-' {
			news = append(news, text)
		}
	}
	oldHTML, newHTML := homeHighlightGo(olds), homeHighlightGo(news)
	out := make([]views.HomeDiffLine, 0, len(raw))
	oldN, newN := 0, 0
	for _, l := range raw {
		ln := views.HomeDiffLine{Kind: "ctx"}
		m, _ := mark(l)
		switch m {
		case '+':
			ln.Kind = "add"
		case '-':
			ln.Kind = "del"
		}
		if ln.Kind != "add" {
			oldN++
			ln.Old = oldN
		}
		if ln.Kind != "del" {
			newN++
			ln.New = newN
		}
		if ln.Kind == "del" {
			ln.HTML = lineAt(oldHTML, oldN)
		} else {
			ln.HTML = lineAt(newHTML, newN)
		}
		out = append(out, ln)
	}
	return out
}

// homeHighlightGo highlights Go source given as lines and returns one
// fragment per line; nil (plain text) if the highlighter declines.
func homeHighlightGo(lines []string) []string {
	html, err := treesitter.Highlight("go", []byte(strings.Join(lines, "\n")+"\n"), treesitter.Options{})
	if err != nil {
		return nil
	}
	return splitHighlightedLines(html)
}

// homeDemoStack is the hero's four reviews. Each diff is the first hunk of
// the review's one file; Adds and Dels are the whole file's totals, as the
// review page's headers show them.
var homeDemoStack = []struct {
	review views.HomeReview
	diff   string
}{
	{views.HomeReview{ID: "R1", Title: "billing: subscription model", Path: "billing/model.go", Status: "added", Adds: 312, Patch: 1}, `+package billing
+
+import "time"
+
+// Plan is a price tier a subscription can be on.
+type Plan string
+
+const (
+    PlanFree Plan = "free"
+    PlanPro  Plan = "pro"
+)
+
+// Subscription ties a namespace to a plan.
+type Subscription struct {
+    ID          string
+    NamespaceID string
+    Plan        Plan
+    RenewsAt    time.Time
+}`},
	{views.HomeReview{ID: "R2", Title: "billing: persistence layer", Path: "billing/store.go", Status: "modified", Adds: 486, Dels: 3, Patch: 2,
		Comment: &views.HomeComment{Where: "store.go:14", Body: "Wrap the insert in a transaction."}}, ` package billing

 import (
     "context"
+    "fmt"
 )

-// CreateSubscription stores a subscription.
+// CreateSubscription stores a subscription and its plan in one transaction.
 func (s *Store) CreateSubscription(ctx context.Context, sub Subscription) error {
-    _, err := s.db.ExecContext(ctx, insertSubscription, sub.ID, sub.Plan)
-    return err
+    tx, err := s.db.BeginTx(ctx, nil)
+    if err != nil {
+        return fmt.Errorf("begin: %w", err)
+    }
+    defer tx.Rollback()
+    if _, err := tx.ExecContext(ctx, insertSubscription, sub.ID, sub.Plan); err != nil {
+        return err
+    }
+    return tx.Commit()
 }`},
	{views.HomeReview{ID: "R3", Title: "billing: POST /api/billing", Path: "api/billing.go", Status: "added", Adds: 540, Patch: 1}, `+package api
+
+import (
+    "encoding/json"
+    "net/http"
+)
+
+// handleBilling moves the caller's namespace to another plan.
+func (s *Server) handleBilling(w http.ResponseWriter, r *http.Request) {
+    var req struct {
+        Plan billing.Plan ` + "`json:\"plan\"`" + `
+    }
+    if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
+        http.Error(w, "bad request", http.StatusBadRequest)
+        return
+    }
+    sub, err := s.billing.ChangePlan(r.Context(), namespaceOf(r), req.Plan)
+    if err != nil {
+        http.Error(w, err.Error(), http.StatusConflict)
+        return
+    }
+    json.NewEncoder(w).Encode(sub)
+}`},
	{views.HomeReview{ID: "R4", Title: "billing: webhook handler", Path: "webhooks/stripe.go", Status: "modified", Adds: 703, Dels: 2, Patch: 1}, ` package webhooks

 import (
+    "io"
     "net/http"
 )

-// Stripe will apply subscription events sent by Stripe.
+// Stripe applies subscription events sent by Stripe.
 func (h *Handler) Stripe(w http.ResponseWriter, r *http.Request) {
-    w.WriteHeader(http.StatusNotImplemented)
+    body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
+    if err != nil {
+        http.Error(w, "read body", http.StatusBadRequest)
+        return
+    }
+    event, err := h.verify(body, r.Header.Get("Stripe-Signature"))
+    if err != nil {
+        http.Error(w, "bad signature", http.StatusUnauthorized)
+        return
+    }
+    h.apply(r.Context(), event)
+    w.WriteHeader(http.StatusOK)
 }`},
}
