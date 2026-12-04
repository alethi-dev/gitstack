package repocreate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

func TestParseRepoArg(t *testing.T) {
	cases := []struct {
		in, defaultNS, ns, name string
		err                     bool
	}{
		{"alice/site", "carol", "alice", "site", false},
		{"site", "carol", "carol", "site", false},
		{"site", "", "", "", true},
		{"alice/site/extra", "carol", "", "", true},
		{"", "carol", "", "", true},
		{"/site", "carol", "", "", true},
		{"alice/", "carol", "", "", true},
	}
	for _, c := range cases {
		ns, name, err := ParseRepoArg(c.in, c.defaultNS)
		if (err != nil) != c.err || ns != c.ns || name != c.name {
			t.Errorf("ParseRepoArg(%q,%q) = (%q,%q,%v); want (%q,%q,err=%v)",
				c.in, c.defaultNS, ns, name, err, c.ns, c.name, c.err)
		}
	}
}

// gs repo create --github from an account with no GitHub: the server's
// Connect answer reads as a sentence and a link, not JSON.
func TestRunGitHubBackedAsksToConnect(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"github_app_user_auth_required","message":"Connect GitHub to create repositories on it, then retry.","details":{"auth_url":"/github/app/user/start?next=%2Fbob"}}}`)
	}))
	defer ts.Close()
	_, err := RunGitHubBacked(context.Background(), &config.Config{Server: ts.URL, Token: "t"}, GitHubBackedOptions{Namespace: "bob", Name: "widget"})
	want := "Connect GitHub to create repositories on it, then retry.\nGitHub: " + ts.URL + "/github/app/user/start?next=%2Fbob"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v; want %q", err, want)
	}
	if strings.Contains(err.Error(), "{") {
		t.Errorf("err shows the JSON: %v", err)
	}
}

// gs repo create --visibility public sends the visibility; without the
// flag the body leaves it to the server.
func TestRunWithOptionsSendsVisibility(t *testing.T) {
	var got string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		_, _ = io.WriteString(w, `{"clone_url":"https://example.test/bob/widget.git"}`)
	}))
	defer ts.Close()
	cfg := &config.Config{Server: ts.URL, Token: "t"}
	if _, err := RunWithOptions(context.Background(), cfg, Options{Namespace: "bob", Name: "widget", Visibility: "public"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"visibility":"public"`) {
		t.Errorf("body = %s; want visibility public", got)
	}
}

// A create refused because the trial of private repos ended reads as the
// server's sentence and names the command that creates the repo public.
func TestRunWithOptionsTrialEnded(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = io.WriteString(w, `{"error":{"code":"plan_required","message":"the 14-day trial of private repos in bob ended on November 25, 2026; buy a plan at https://gitstack.sh/buy?ns=bob&reason=private_trial, or create the repo public","details":{"feature":"private_trial","trial_ended":"2026-11-25T00:00:00Z"}}}`)
	}))
	defer ts.Close()
	_, err := RunWithOptions(context.Background(), &config.Config{Server: ts.URL, Token: "t"}, Options{Namespace: "bob", Name: "widget"})
	want := "the 14-day trial of private repos in bob ended on November 25, 2026; buy a plan at https://gitstack.sh/buy?ns=bob&reason=private_trial, or create the repo public\nnext: gs repo create bob/widget --visibility public"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v; want %q", err, want)
	}
}

// Any other refusal reads as the server's message, not its JSON.
func TestRunWithOptionsRefusalIsReadable(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"repo_exists","message":"bob/widget already exists"}}`)
	}))
	defer ts.Close()
	_, err := RunWithOptions(context.Background(), &config.Config{Server: ts.URL, Token: "t"}, Options{Namespace: "bob", Name: "widget"})
	if err == nil || err.Error() != "bob/widget already exists" {
		t.Fatalf("err = %v; want the server's message", err)
	}
}
