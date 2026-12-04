package reviewclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// TestFetchBranchSignalsOptIn pins that only FetchBranchWithSignals asks the
// server for the per-review counts. The counts cost a projection per review,
// so the plain fetch every command runs must not trigger them.
func TestFetchBranchSignalsOptIn(t *testing.T) {
	var gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"manifest": null, "reviews": []}`))
	}))
	defer ts.Close()
	c := New(&config.Config{Server: ts.URL})

	if _, err := FetchBranch(context.Background(), c, "ns/repo", "feat"); err != nil {
		t.Fatal(err)
	}
	if gotQuery != "" {
		t.Errorf("plain FetchBranch sent query %q; want none", gotQuery)
	}

	if _, err := FetchBranchWithSignals(context.Background(), c, "ns/repo", "feat"); err != nil {
		t.Fatal(err)
	}
	if gotQuery != "signals=1" {
		t.Errorf("FetchBranchWithSignals sent query %q; want signals=1", gotQuery)
	}
}

// TestFetchBranchSignalsDistinguishAbsentFromZero is the client half of the
// unknown-vs-zero rule: a server that reports 0 and a server that reports
// nothing must not decode the same way.
func TestFetchBranchSignalsDistinguishAbsentFromZero(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"manifest": {"branch": "feat", "reviews": []},
			"reviews": [
				{"review_id": "R1", "status": "open", "lgtm_count": 0, "open_threads": 0},
				{"review_id": "R2", "status": "open", "lgtm_count": 2, "open_threads": 3},
				{"review_id": "R3", "status": "open"}
			]
		}`))
	}))
	defer ts.Close()

	bm, err := FetchBranchWithSignals(context.Background(), New(&config.Config{Server: ts.URL}), "ns/repo", "feat")
	if err != nil {
		t.Fatal(err)
	}
	if len(bm.Reviews) != 3 {
		t.Fatalf("reviews = %+v", bm.Reviews)
	}
	zero := bm.Reviews[0]
	if zero.LGTMCount == nil || *zero.LGTMCount != 0 || zero.OpenThreads == nil || *zero.OpenThreads != 0 {
		t.Errorf("reported zeros decoded as %v/%v; want pointers to 0", zero.LGTMCount, zero.OpenThreads)
	}
	counted := bm.Reviews[1]
	if counted.LGTMCount == nil || *counted.LGTMCount != 2 || counted.OpenThreads == nil || *counted.OpenThreads != 3 {
		t.Errorf("counts decoded as %v/%v; want 2/3", counted.LGTMCount, counted.OpenThreads)
	}
	absent := bm.Reviews[2]
	if absent.LGTMCount != nil || absent.OpenThreads != nil {
		t.Errorf("absent counts decoded as %v/%v; want nil", absent.LGTMCount, absent.OpenThreads)
	}
}

// TestReviewStorageUnavailableReadsPlainly pins the message for the server's
// 503 while its review storage is down: a sentence saying what is wrong and
// what to do, never the raw JSON envelope, and still matchable by code.
func TestReviewStorageUnavailableReadsPlainly(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"review_storage_unavailable","message":"review storage is unavailable, try again","request_id":"bkpfqcuy5m"}}`))
	}))
	defer ts.Close()

	_, err := FetchBranch(context.Background(), New(&config.Config{Server: ts.URL}), "ns/repo", "feat")
	if !IsErrorCode(err, CodeReviewStorageUnavailable) {
		t.Fatalf("err = %v, want code %s", err, CodeReviewStorageUnavailable)
	}
	if got := err.Error(); got != ReviewStorageUnavailableMsg {
		t.Errorf("message = %q, want %q", got, ReviewStorageUnavailableMsg)
	}
}

func TestReviewURL(t *testing.T) {
	for _, tc := range []struct{ server, want string }{
		{"https://gitstack.sh", "https://gitstack.sh/acme/web/reviews/R12"},
		{"https://127.0.0.1:20443/", "https://127.0.0.1:20443/acme/web/reviews/R12"},
	} {
		if got := ReviewURL(tc.server, "acme/web", "R12"); got != tc.want {
			t.Errorf("ReviewURL(%q) = %q; want %q", tc.server, got, tc.want)
		}
	}
}

// A branch manifest or review summary whose ids gs would hand to git is
// refused at decode when they are not object ids or branch names.
func TestFetchBranchRefusesInvalidServerIDs(t *testing.T) {
	const tip = "0123456789abcdef0123456789abcdef01234567"
	cases := map[string]string{
		"manifest tip":        `{"manifest":{"branch":"feat","branch_tip":"","reviews":[{"review_id":"R1","tip_sha":"--output=x"}]},"reviews":[]}`,
		"manifest branch_tip": `{"manifest":{"branch":"feat","branch_tip":"--all","reviews":[]},"reviews":[]}`,
		"patchset tip":        `{"reviews":[{"review_id":"R1","patchsets":[{"num":1,"tip_sha":"--output=x"}]}]}`,
		"patchset commit":     `{"reviews":[{"review_id":"R1","patchsets":[{"num":1,"tip_sha":"` + tip + `","commit_shas":["HEAD~1"]}]}]}`,
		"rebase target":       `{"reviews":[{"review_id":"R1","rebase_onto_sha":"-S"}]}`,
		"base branch":         `{"reviews":[{"review_id":"R1","base_branch":"--orphan"}]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer ts.Close()
			_, err := FetchBranch(context.Background(), New(&config.Config{Server: ts.URL}), "ns/repo", "feat")
			if err == nil || !strings.Contains(err.Error(), "the server sent") {
				t.Fatalf("err = %v; want a refusal naming the server", err)
			}
		})
	}
	// Well-formed ids pass.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"manifest":{"branch":"feat","branch_tip":"` + tip + `","reviews":[{"review_id":"R1","tip_sha":"` + tip + `"}]},` +
			`"reviews":[{"review_id":"R1","base_branch":"main","patchsets":[{"num":1,"tip_sha":"` + tip + `","commit_shas":["` + tip + `"]}]}]}`))
	}))
	defer ts.Close()
	if _, err := FetchBranch(context.Background(), New(&config.Config{Server: ts.URL}), "ns/repo", "feat"); err != nil {
		t.Fatalf("well-formed branch refused: %v", err)
	}
}
