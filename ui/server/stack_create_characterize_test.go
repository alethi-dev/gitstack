package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

var updateCreateGolden = flag.Bool("update-create", false, "rewrite testdata/snapshots/characterize_stack_create.json")

// TestCharacterizeWebReviewCreate pins the two web forms that open a review
// (a branch-delta review and a review over a stack's uncovered commits)
// before they move behind gitserver.Stacks.CreateReview: status, body,
// redirect, live events, and the review record and manifest each create
// writes. SHAs, ULIDs and times are normalized.
func TestCharacterizeWebReviewCreate(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})

	var mu sync.Mutex
	var out []any
	opts.Bus.SetForward(func(ev events.Event, topics []string) {
		var payload any
		_ = json.Unmarshal(ev.Payload, &payload)
		mu.Lock()
		defer mu.Unlock()
		out = append(out, map[string]any{"event": ev.Name, "payload": payload, "topics": topics})
	})
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		// CI has no global git identity; commit-tree needs one.
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(b))
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(path string, form url.Values, htmx bool) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, hs.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		mu.Lock()
		defer mu.Unlock()
		out = append(out, map[string]any{"request": "POST " + path + " " + form.Encode(), "status": res.StatusCode,
			"body": string(body), "hx_redirect": res.Header.Get("HX-Redirect"), "location": res.Header.Get("Location")})
	}
	snapshot := func(branch string) {
		t.Helper()
		all, err := storetest.ListReviews(context.Background(), bare, store.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := refs.ManifestRef(branch)
		var m *manifest.Manifest
		if blob, err := refs.ReadTip(context.Background(), bare, ref); err == nil {
			if m, err = manifest.UnmarshalBlob([]byte(git("cat-file", "-p", blob))); err != nil {
				t.Fatal(err)
			}
		}
		desc, _, _ := storetest.LoadBranchDescription(context.Background(), bare, branch)
		mu.Lock()
		defer mu.Unlock()
		out = append(out, map[string]any{"reviews": all, "manifest": m, "description": desc})
	}

	// Branch-delta refusals, then a create.
	for _, f := range []url.Values{
		{"base": {"main"}, "compare": {"main"}},
		{"base": {"main"}, "compare": {"nope"}},
		{"base": {"-x"}, "compare": {"feature"}},
		{"base": {"feature"}, "compare": {"main"}},
		{"base": {"feature"}, "compare": {"feature2"}},
	} {
		post("/alice/site/reviews/from-branches", f, false)
	}
	git("update-ref", "refs/heads/feature2", git("rev-parse", "refs/heads/feature"))
	post("/alice/site/reviews/from-branches", url.Values{"base": {"feature"}, "compare": {"main"}}, false)
	post("/alice/site/reviews/from-branches", url.Values{"base": {"main"}, "compare": {"feature"}}, true)
	snapshot("feature")
	post("/alice/site/reviews/from-branches", url.Values{"base": {"main"}, "compare": {"feature"}, "title": {"again"}}, false)
	post("/alice/site/reviews/from-branches", url.Values{"base": {"feature"}, "compare": {"feature2"}}, false)
	post("/alice/site/reviews/from-branches", url.Values{"base": {"feature2"}, "compare": {"main"}, "title": {"x"}}, false)

	// Uncovered: nothing above the stack yet, then a commit above it.
	post("/alice/site/branches/feature/uncovered/reviews", url.Values{"title": {"t"}}, true)
	tip := git("rev-parse", "refs/heads/feature")
	next := git("commit-tree", tip+"^{tree}", "-p", tip, "-m", "more work")
	git("update-ref", "refs/heads/feature", next)
	post("/alice/site/branches/feature/uncovered/reviews", url.Values{"description": {"why this stack"}}, false)
	snapshot("feature")
	next2 := git("commit-tree", tip+"^{tree}", "-p", next, "-m", "even more")
	git("update-ref", "refs/heads/feature", next2)
	post("/alice/site/branches/feature/uncovered/reviews", url.Values{"title": {"top"}, "description": {"ignored, one is set"}}, true)
	snapshot("feature")
	post("/alice/site/branches/nobranch/uncovered/reviews", url.Values{}, false)

	mu.Lock()
	raw, err := json.Marshal(out)
	mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal([]byte(normalizeCreateIDs(string(raw))), &v); err != nil {
		t.Fatal(err)
	}
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join("testdata", "snapshots", "characterize_stack_create.json")
	if *updateCreateGolden {
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update-create to create): %v", err)
	}
	if !bytes.Equal(want, body) {
		got := filepath.Join(t.TempDir(), "got.json")
		_ = os.WriteFile(got, body, 0o644)
		t.Errorf("web review create differs from %s; got written to %s", path, got)
	}
}

var (
	createSHA  = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	createULID = regexp.MustCompile(`\b[0-9A-HJKMNP-TV-Z]{26}\b`)
	createTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

func normalizeCreateIDs(s string) string {
	s = createTime.ReplaceAllString(s, "<time>")
	for _, re := range []struct {
		re     *regexp.Regexp
		prefix string
	}{{createSHA, "sha"}, {createULID, "ulid"}} {
		names := map[string]string{}
		s = re.re.ReplaceAllStringFunc(s, func(m string) string {
			if n, ok := names[m]; ok {
				return n
			}
			n := fmt.Sprintf("<%s%d>", re.prefix, len(names)+1)
			names[m] = n
			return n
		})
	}
	return s
}
