package review

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

const mirrorStaleBody = `{"error":{"code":"checks_missing",` +
	`"message":"required checks have not reported for this review tip",` +
	`"details":{"review_id":"R1","mirror_stale":true,` +
	`"mirror_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",` +
	`"forge_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",` +
	`"required_action":"run gs repo resync-github so GitHub receives the commits, then wait for checks"}}}`

// A checks_missing refusal carrying mirror_stale means GitHub never received
// the commits: waiting for CI can never succeed and --skip-checks would land
// unbuilt code. The submit error must say the mirror is behind, name both
// tips, and point at gs repo resync-github instead (issue #243).
func TestRunSubmitMirrorStaleRefusalPointsAtResync(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/land", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(mirrorStaleBody))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Submit: true, ReviewID: "R1", Stdout: io.Discard,
	})
	if err == nil {
		t.Fatal("submit succeeded; want checks_missing refusal")
	}
	for _, want := range []string{
		"GitHub mirror is behind",
		"the mirror has aaaaaaa",
		"the forge has bbbbbbb",
		"gs repo resync-github",
		"do not use --skip-checks",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if strings.ContainsAny(err.Error(), "—–") {
		t.Errorf("error contains an em or en dash: %q", err)
	}
}

// The stack submit path gets the same rendering.
func TestRunSubmitStackMirrorStaleRefusalPointsAtResync(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/land_stack", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(mirrorStaleBody))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Submit: true, Stack: true, Branch: "feat", Workdir: wd, Stdout: io.Discard,
	})
	if err == nil {
		t.Fatal("stack submit succeeded; want checks_missing refusal")
	}
	for _, want := range []string{"GitHub mirror is behind", "gs repo resync-github", "do not use --skip-checks"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

// A refusal can carry mirror_stale and a tested boundary together (CI passed
// a lower boundary, then a server-side move left the branch tip stale). The
// boundary hint is the immediately actionable remedy (landing re-mirrors the
// branch), so it must appear alongside the mirror-stale explanation with
// resync as the alternative.
func TestRunSubmitMirrorStaleWithTestedBoundaryKeepsBoundaryHint(t *testing.T) {
	body := `{"error":{"code":"checks_missing",` +
		`"message":"required checks have not reported for this review tip",` +
		`"details":{"review_id":"R3","tested_boundary_review_id":"R2",` +
		`"mirror_stale":true,` +
		`"mirror_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",` +
		`"forge_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",` +
		`"required_action":"run gs repo resync-github so GitHub receives the commits, then wait for checks"}}}`
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R3/land", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(body))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Submit: true, ReviewID: "R3", Stdout: io.Discard,
	})
	if err == nil {
		t.Fatal("submit succeeded; want checks_missing refusal")
	}
	for _, want := range []string{
		"GitHub mirror is behind",
		"the mirror has aaaaaaa",
		"the forge has bbbbbbb",
		"next: gs submit R2",
		"landing re-mirrors the branch",
		"or: gs repo resync-github",
		"do not use --skip-checks",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
	if strings.ContainsAny(err.Error(), "—–") {
		t.Errorf("error contains an em or en dash: %q", err)
	}
}

// Without mirror_stale (older server, or a genuinely untested tip) the
// checks_missing error renders as before.
func TestRunSubmitPlainChecksMissingUnchanged(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R1/land", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"checks_missing","message":"required checks have not reported for this review tip","details":{"review_id":"R1"}}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{
		RepoName: "demo", Submit: true, ReviewID: "R1", Stdout: io.Discard,
	})
	if err == nil {
		t.Fatal("submit succeeded; want checks_missing refusal")
	}
	if strings.Contains(err.Error(), "mirror") {
		t.Errorf("plain checks_missing mentioned the mirror: %q", err)
	}
}
