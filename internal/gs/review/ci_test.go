package review

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRunCIPrintsRequestAndNextStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		already bool
		want    string
	}{
		{"new", false, "CI requested for R4 at abcdef1 (GitHub branch gitstack/ci/R4)"},
		{"repeat", true, "CI already requested for R4 at abcdef1 (GitHub branch gitstack/ci/R4)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			serveReviewTip(mux, "R4", "abcdef1234567890000000000000000000000000")
			mux.HandleFunc("/api/v1/repos/demo/reviews/R4/ci", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("method = %s; want POST", r.Method)
				}
				already := "false"
				if tc.already {
					already = "true"
				}
				w.Write([]byte(`{"review_id":"R4","tip_sha":"abcdef1234567890000000000000000000000000","ci_branch":"gitstack/ci/R4",` +
					`"already_requested":` + already + `,"github_mirror":{"state":"ok"}}`))
			})
			cfg, _ := newStub(t, mux)
			var out bytes.Buffer
			if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R4", Stdout: &out}); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{tc.want, "next: gs submit R4 once checks pass"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output %q missing %q", out.String(), want)
				}
			}
		})
	}
}

func TestRunCIRefusalPassesThrough(t *testing.T) {
	mux := http.NewServeMux()
	serveReviewTip(mux, "R4", "abcdef1234567890000000000000000000000000")
	mux.HandleFunc("/api/v1/repos/demo/reviews/R4/ci", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"ci_unavailable","message":"this repo has no GitHub mirror, so there is no CI to run"}}`))
	})
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R4", Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "no GitHub mirror") {
		t.Fatalf("err = %v; want the ci_unavailable refusal", err)
	}
}

// A checks_missing refusal for an untested lower boundary points at gs
// review ci: waiting can never help, since CI runs by itself only on the top.
func TestRunSubmitUntestedBoundaryPointsAtReviewCI(t *testing.T) {
	for _, tc := range []struct {
		name    string
		details string
		want    []string
		notWant string
	}{
		{
			name:    "runnable",
			details: `"ci_runnable":true`,
			want: []string{
				"CI runs by itself only on the top of the stack, so it has not run on R2.",
				"next: gs review ci R2, then gs submit R2 once checks pass",
			},
		},
		{
			name:    "requested",
			details: `"ci_runnable":true,"ci_requested":true`,
			want: []string{
				"CI was requested for R2 and has not reported yet.",
				"next: wait for the CI run on R2 to report, then gs submit R2",
			},
			notWant: "gs review ci",
		},
		{
			name:    "tested boundary above",
			details: `"ci_runnable":true,"tested_boundary_review_id":"R3"`,
			want: []string{
				"next: gs submit R3   (land through the tested boundary)",
				"or: gs review ci R2, then gs submit R2 once checks pass   (land only through R2)",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"error":{"code":"checks_missing","message":"required checks have not reported for this review tip",` +
				`"details":{"review_id":"R2",` + tc.details + `}}}`
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v1/repos/demo/reviews/R2/land", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(body))
			})
			cfg, _ := newStub(t, mux)
			err := Run(context.Background(), cfg, Options{RepoName: "demo", Submit: true, ReviewID: "R2", Stdout: io.Discard})
			if err == nil {
				t.Fatal("submit succeeded; want checks_missing refusal")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err, want)
				}
			}
			if tc.notWant != "" && strings.Contains(err.Error(), tc.notWant) {
				t.Errorf("error %q should not contain %q", err, tc.notWant)
			}
			if strings.ContainsAny(err.Error(), "—–") {
				t.Errorf("error contains an em or en dash: %q", err)
			}
		})
	}
}

// A repo with only a CI integration (Buildkite) answers with its builds
// and no GitHub branch.
func TestRunCIPrintsIntegrationBuilds(t *testing.T) {
	mux := http.NewServeMux()
	serveReviewTip(mux, "R4", "abcdef1234567890000000000000000000000000")
	mux.HandleFunc("/api/v1/repos/demo/reviews/R4/ci", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"review_id":"R4","tip_sha":"abcdef1234567890000000000000000000000000","already_requested":false,` +
			`"builds":[{"integration":"01X","kind":"buildkite","name":"api","url":"https://buildkite.com/acme/api/builds/7","existing":false}]}`))
	})
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R4", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"CI requested for R4 at abcdef1\n", "buildkite:api started https://buildkite.com/acme/api/builds/7"} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "GitHub branch") {
		t.Errorf("output %q names a GitHub branch", got)
	}
}
