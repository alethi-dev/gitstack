package review

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// serveReviewTip answers GET .../reviews/<id> with one patchset at tip, the
// read gs review ci makes before it asks for CI.
func serveReviewTip(mux *http.ServeMux, id, tip string) {
	mux.HandleFunc("/api/v1/repos/demo/reviews/"+id, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"review_id": id, "status": "open",
			"patchsets": []map[string]any{{"num": 1, "tip_sha": strings.Repeat("0", 40)}, {"num": 2, "tip_sha": tip}},
		})
	})
}

// laneCIServer serves a lane review R12 at tip 3f9c2a1... and answers its
// /ci request with status and body, recording the request body. HOME is a
// fresh folder, so the tips gs records (ci-shown.json) stay in the test.
func laneCIServer(t *testing.T, status int, body string) (*http.ServeMux, *map[string]any) {
	t.Helper()
	return laneCIServerAt(t, "3f9c2a1b5d000000000000000000000000000000", status, body)
}

// laneCIServerAt is laneCIServer with R12's latest tip at tip.
func laneCIServerAt(t *testing.T, tip string, status int, body string) (*http.ServeMux, *map[string]any) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	serveReviewTip(mux, "R12", tip)
	got := map[string]any{}
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/ci", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Errorf("request body %q: %v", raw, err)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
	return mux, &got
}

// A maintainer's gs review ci on a lane names the latest tip the server
// shows and prints the approval, the checks it asked for, and when to land.
func TestRunCIApprovesLane(t *testing.T) {
	mux, req := laneCIServer(t, 200, `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","branch":"lane/x",`+
		`"already_requested":false,"checks_started":true,"checks":["build","lint"],`+
		`"ci_approval":{"by":"bob","tip":"3f9c2a1b5d000000000000000000000000000000","patchset":2,"fresh":true}}`)
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	if (*req)["tip_sha"] != "3f9c2a1b5d000000000000000000000000000000" {
		t.Errorf("tip_sha = %v; want the latest patchset's tip", (*req)["tip_sha"])
	}
	if _, ok := (*req)["confirm_ci_files"]; ok {
		t.Errorf("request %v confirms CI files without --allow-ci-changes", *req)
	}
	want := "approved CI for R12 at 3f9c2a1\n" +
		"  build requested\n" +
		"  lint requested\n" +
		"next: gs submit R12 once checks pass\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// Asking again on an approved tip says so, and asks for nothing new.
func TestRunCIApprovedAgain(t *testing.T) {
	mux, _ := laneCIServer(t, 200, `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","branch":"lane/x",`+
		`"already_requested":true,"checks_started":true,"checks":[],`+
		`"ci_approval":{"by":"bob","tip":"3f9c2a1b5d000000000000000000000000000000","patchset":2,"fresh":false}}`)
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	if want := "CI already approved for R12 at 3f9c2a1\nnext: gs submit R12 once checks pass\n"; out.String() != want {
		t.Errorf("output %q; want %q", out.String(), want)
	}
}

// --json prints the server's response as it is.
func TestRunCIJSONCarriesServerFields(t *testing.T) {
	mux, _ := laneCIServer(t, 200, `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","checks_started":true,`+
		`"ci_approval":{"by":"bob","tip":"3f9c2a1b5d000000000000000000000000000000","patchset":2,"fresh":true},"rerun":[7001]}`)
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	opts := Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: &out}
	opts.Render.JSON = true
	if err := Run(context.Background(), cfg, opts); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("output %q is not one JSON document: %v", out.String(), err)
	}
	approval, _ := got["ci_approval"].(map[string]any)
	if got["checks_started"] != true || approval["by"] != "bob" || approval["patchset"] != float64(2) || got["rerun"] == nil {
		t.Errorf("JSON = %v; want the server's fields", got)
	}
}

// Someone who cannot write the repo is told who approves, with the
// server's code for --json.
func TestRunCINonWriterOnLane(t *testing.T) {
	mux, _ := laneCIServer(t, 403, `{"error":{"code":"lane_ci_approval","message":"a maintainer approves CI for a contributor's lane"}}`)
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: io.Discard})
	if err == nil || err.Error() != "a maintainer approves CI for a contributor's lane" {
		t.Fatalf("err = %v", err)
	}
	if code := clierr.Code(err); code != "lane_ci_approval" {
		t.Errorf("code = %q; want lane_ci_approval", code)
	}
}

// A contributor's push between the read and the approval: nothing ran,
// and gs sends the maintainer back to the new patchset.
func TestRunCITipMoved(t *testing.T) {
	mux, _ := laneCIServer(t, 409, `{"error":{"code":"tip_moved","message":"R12 has a new patchset since you looked; approve its latest tip",`+
		`"details":{"review_id":"R12","tip_sha":"9e8d7c6b5a000000000000000000000000000000","patchset":3}}}`)
	cfg, _ := newStub(t, mux)
	err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: io.Discard})
	want := "R12 moved to a new patchset (3, 9e8d7c6); CI not approved\nnext: gs review diff R12, then gs review ci R12"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v; want %q", err, want)
	}
	if clierr.Code(err) != "tip_moved" {
		t.Errorf("code = %q; want tip_moved", clierr.Code(err))
	}
	if d := clierr.Describe(err); d.Hint != "gs review diff R12, then gs review ci R12" {
		t.Errorf("--json hint = %q", d.Hint)
	}
}

const ciFilesChangedBody = `{"error":{"code":"ci_files_changed","message":"R12 changes the CI you are about to run",` +
	`"details":{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","required_action":"read the change to these files, then approve again with confirm_ci_files",` +
	`"files":[{"path":".github/workflows/ci.yml","added":3,"removed":0},{"path":".buildkite/pipeline.yml","added":2,"removed":1}]}}}`

// A lane that changes CI setup files is refused until the command names
// --allow-ci-changes: the warning and the files print, then the refusal,
// and gs exits non-zero.
func TestRunCIFilesChangedRefuses(t *testing.T) {
	mux, req := laneCIServer(t, 409, ciFilesChangedBody)
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: &out})
	if err == nil {
		t.Fatal("gs review ci succeeded on a lane that changes CI files")
	}
	if _, ok := (*req)["confirm_ci_files"]; ok {
		t.Errorf("request %v confirms CI files without --allow-ci-changes", *req)
	}
	wantOut := "warning: this review changes the CI you are about to run\n" +
		"  .github/workflows/ci.yml  +3\n" +
		"  .buildkite/pipeline.yml   +2 -1\n"
	if out.String() != wantOut {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), wantOut)
	}
	// main prints the error as "gs: <error>".
	wantErr := "CI not approved\nnext: gs review diff R12, then gs review ci R12 --allow-ci-changes"
	if err.Error() != wantErr {
		t.Errorf("err = %q; want %q", err, wantErr)
	}
	if code := clierr.Code(err); code != "ci_files_changed" {
		t.Errorf("code = %q; want ci_files_changed", code)
	}
}

// Under --json nothing but JSON reaches stdout; the files go in the
// error's message.
func TestRunCIFilesChangedJSON(t *testing.T) {
	mux, _ := laneCIServer(t, 409, ciFilesChangedBody)
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	opts := Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: &out}
	opts.Render.JSON = true
	err := Run(context.Background(), cfg, opts)
	if err == nil {
		t.Fatal("gs review ci --json succeeded on a lane that changes CI files")
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q; want nothing", out.String())
	}
	d := clierr.Describe(err)
	if d.Code != "ci_files_changed" || !strings.Contains(d.Message, ".buildkite/pipeline.yml   +2 -1") ||
		d.Hint != "gs review diff R12, then gs review ci R12 --allow-ci-changes" {
		t.Errorf("envelope = %+v", d)
	}
}

// --allow-ci-changes confirms the tip whose files the refusal printed, not
// the latest one: the contributor pushed B after gs showed A's files, so gs
// sends A, skips the read of the latest tip, and the server answers
// tip_moved instead of running B. An approval clears the recorded tip.
func TestRunCIAllowCIChangesConfirms(t *testing.T) {
	mux := http.NewServeMux()
	t.Setenv("HOME", t.TempDir())
	reads := 0
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		reads++
		json.NewEncoder(w).Encode(map[string]any{
			"review_id": "R12", "status": "open",
			"patchsets": []map[string]any{{"num": 1, "tip_sha": "3f9c2a1b5d000000000000000000000000000000"}, {"num": 2, "tip_sha": "9e8d7c6b5a000000000000000000000000000000"}},
		})
	})
	req := map[string]any{}
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/ci", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("request body %q: %v", raw, err)
		}
		w.Write([]byte(`{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","checks_started":true,` +
			`"ci_approval":{"by":"bob","tip":"3f9c2a1b5d000000000000000000000000000000","patchset":1,"fresh":true}}`))
	})
	cfg, _ := newStub(t, mux)
	if err := recordCIShown(cfg.Server, "demo", "R12", "3f9c2a1b5d000000000000000000000000000000"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, AllowCIChanges: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	if req["confirm_ci_files"] != true || req["tip_sha"] != "3f9c2a1b5d000000000000000000000000000000" {
		t.Errorf("request = %v; want confirm_ci_files and the tip gs showed (3f9c2a1b5d000000000000000000000000000000)", req)
	}
	if reads != 0 {
		t.Errorf("gs read the latest tip %d times; want none with a recorded tip", reads)
	}
	if !strings.HasPrefix(out.String(), "approved CI for R12 at 3f9c2a1\n") {
		t.Errorf("output = %q", out.String())
	}
	if tip := ciShownTip(cfg.Server, "demo", "R12"); tip != "" {
		t.Errorf("recorded tip after the approval = %q; want none", tip)
	}
}

// --allow-ci-changes with no recorded tip (first run, another machine)
// confirms nothing: it sends the latest tip, so the server approves a lane
// with no CI files or refuses with the list.
func TestRunCIAllowCIChangesWithoutShownTip(t *testing.T) {
	mux, req := laneCIServer(t, 200, `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","checks_started":true,`+
		`"ci_approval":{"by":"bob","tip":"3f9c2a1b5d000000000000000000000000000000","patchset":2,"fresh":true}}`)
	cfg, _ := newStub(t, mux)
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, AllowCIChanges: true, ReviewID: "R12", Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if (*req)["tip_sha"] != "3f9c2a1b5d000000000000000000000000000000" {
		t.Errorf("tip_sha = %v; want the latest patchset's tip", (*req)["tip_sha"])
	}
	if _, ok := (*req)["confirm_ci_files"]; ok {
		t.Errorf("request %v confirms CI files gs never showed", *req)
	}
}

// A ci_files_changed refusal records the tip it named, under --json too,
// and the next --allow-ci-changes confirms it.
func TestRunCIFilesChangedRecordsTip(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		name := "text"
		if asJSON {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			mux, _ := laneCIServerAt(t, "9e8d7c6b5a000000000000000000000000000000", 409, ciFilesChangedBody)
			cfg, _ := newStub(t, mux)
			opts := Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: io.Discard}
			opts.Render.JSON = asJSON
			if err := Run(context.Background(), cfg, opts); clierr.Code(err) != "ci_files_changed" {
				t.Fatalf("err = %v; want ci_files_changed", err)
			}
			if tip := ciShownTip(cfg.Server, "demo", "R12"); tip != "3f9c2a1b5d000000000000000000000000000000" {
				t.Errorf("recorded tip = %q; want the refusal's 3f9c2a1b5d000000000000000000000000000000", tip)
			}
		})
	}
}

// tip_moved drops the recorded tip, so the next --allow-ci-changes
// confirms nothing until a refusal lists the new tip's files.
func TestRunCITipMovedForgetsShownTip(t *testing.T) {
	mux, req := laneCIServer(t, 409, `{"error":{"code":"tip_moved","message":"R12 has a new patchset since you looked; approve its latest tip",`+
		`"details":{"review_id":"R12","tip_sha":"9e8d7c6b5a000000000000000000000000000000","patchset":3}}}`)
	cfg, _ := newStub(t, mux)
	if err := recordCIShown(cfg.Server, "demo", "R12", "3f9c2a1b5d000000000000000000000000000000"); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, AllowCIChanges: true, ReviewID: "R12", Stdout: io.Discard})
	if clierr.Code(err) != "tip_moved" {
		t.Fatalf("err = %v; want tip_moved", err)
	}
	if (*req)["confirm_ci_files"] != true || (*req)["tip_sha"] != "3f9c2a1b5d000000000000000000000000000000" {
		t.Errorf("request = %v; want the recorded tip confirmed", *req)
	}
	if tip := ciShownTip(cfg.Server, "demo", "R12"); tip != "" {
		t.Errorf("recorded tip after tip_moved = %q; want none", tip)
	}
}

// --tip names the shown tip by hand: gs sends it with the confirm, in
// place of any recorded tip, and reads nothing first.
func TestRunCITipConfirmsNamedTip(t *testing.T) {
	const full = "3f9c2a1b5d00000000000000000000000000beef"
	t.Setenv("HOME", t.TempDir())
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12", func(w http.ResponseWriter, r *http.Request) {
		t.Error("gs review ci --tip read the latest tip")
	})
	req := map[string]any{}
	mux.HandleFunc("/api/v1/repos/demo/reviews/R12/ci", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("request body %q: %v", raw, err)
		}
		w.Write([]byte(`{"review_id":"R12","tip_sha":"` + full + `","ci_approval":{"by":"bob","tip":"` + full + `","patchset":2,"fresh":true}}`))
	})
	cfg, _ := newStub(t, mux)
	if err := recordCIShown(cfg.Server, "demo", "R12", "0000000aaa"); err != nil {
		t.Fatal(err)
	}
	opts := Options{RepoName: "demo", CI: true, AllowCIChanges: true, CITip: full, ReviewID: "R12", Stdout: io.Discard}
	if err := Run(context.Background(), cfg, opts); err != nil {
		t.Fatal(err)
	}
	if req["tip_sha"] != full || req["confirm_ci_files"] != true {
		t.Errorf("request = %v; want the --tip SHA confirmed", req)
	}
}

// A short --tip is matched against the review's patchset tips, since the
// server compares whole SHAs. A tip the review has moved past is still
// sent, and the server answers tip_moved.
func TestRunCIShortTipMatchesPatchset(t *testing.T) {
	for _, tc := range []struct{ tip, want string }{
		{"3F9C2A1", "3f9c2a1b5d000000000000000000000000000000"},
		{"0000000", strings.Repeat("0", 40)},
	} {
		t.Run(tc.tip, func(t *testing.T) {
			mux, req := laneCIServer(t, 200, `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000"}`)
			cfg, _ := newStub(t, mux)
			opts := Options{RepoName: "demo", CI: true, AllowCIChanges: true, CITip: tc.tip, ReviewID: "R12", Stdout: io.Discard}
			if err := Run(context.Background(), cfg, opts); err != nil {
				t.Fatal(err)
			}
			if (*req)["tip_sha"] != tc.want || (*req)["confirm_ci_files"] != true {
				t.Errorf("request = %v; want tip_sha %s confirmed", *req, tc.want)
			}
		})
	}
	mux, _ := laneCIServer(t, 200, `{}`)
	cfg, _ := newStub(t, mux)
	for _, tip := range []string{"beef123", "xyz1234", "3f9"} {
		opts := Options{RepoName: "demo", CI: true, AllowCIChanges: true, CITip: tip, ReviewID: "R12", Stdout: io.Discard}
		if err := Run(context.Background(), cfg, opts); err == nil {
			t.Errorf("--tip %s succeeded; want it refused", tip)
		}
	}
}

// When gs cannot save the tip it warned about, --allow-ci-changes alone
// would refuse again, so the refusal names the tip for --tip, in a
// terminal and under --json.
func TestRunCIFilesChangedSaveFailure(t *testing.T) {
	const next = "next: gs review diff R12, then gs review ci R12 --allow-ci-changes --tip 3f9c2a1"
	for _, asJSON := range []bool{false, true} {
		name := "text"
		if asJSON {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			mux, _ := laneCIServer(t, 409, ciFilesChangedBody)
			// A file where the config folder goes: the save fails.
			if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".config"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".config", "gs"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, _ := newStub(t, mux)
			var out bytes.Buffer
			opts := Options{RepoName: "demo", CI: true, ReviewID: "R12", Stdout: &out}
			opts.Render.JSON = asJSON
			err := Run(context.Background(), cfg, opts)
			if clierr.Code(err) != "ci_files_changed" {
				t.Fatalf("err = %v; want ci_files_changed", err)
			}
			lines := strings.Split(err.Error(), "\n")
			if len(lines) < 2 || lines[len(lines)-1] != next ||
				!strings.HasPrefix(lines[len(lines)-2], "warning: gs could not save which version it warned you about (") ||
				!strings.HasSuffix(lines[len(lines)-2], "not a directory)") {
				t.Errorf("err = %q; want the save warning, then %q", err, next)
			}
			if asJSON {
				if d := clierr.Describe(err); d.Hint != strings.TrimPrefix(next, "next: ") {
					t.Errorf("--json hint = %q", d.Hint)
				}
				return
			}
			if !strings.HasPrefix(err.Error(), "CI not approved\nwarning: gs could not save") {
				t.Errorf("err = %q; want CI not approved first", err)
			}
			wantOut := "warning: this review changes the CI you are about to run\n" +
				"  .github/workflows/ci.yml  +3\n" +
				"  .buildkite/pipeline.yml   +2 -1\n"
			if out.String() != wantOut {
				t.Errorf("output:\n%s\nwant:\n%s", out.String(), wantOut)
			}
		})
	}
}

// A file with no counted lines (a binary file, a pure rename) lists alone,
// and a path's control characters print escaped.
func TestCIFileLinesWithoutCounts(t *testing.T) {
	got := ciFileLines([]reviewclient.CIFile{{Path: "go.mod", Added: 1}, {Path: ".github/logo.png"}, {Path: "a\x1b[31m.yml", Removed: 2}})
	want := "  go.mod            +1\n  .github/logo.png\n  a\\x1b[31m.yml     -2\n"
	if got != want {
		t.Errorf("ciFileLines:\n%q\nwant:\n%q", got, want)
	}
}

// cancelServer answers POST .../reviews/<id>/checks/cancel with body.
func cancelServer(t *testing.T, id, body string) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/reviews/"+id+"/checks/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s; want POST", r.Method)
		}
		w.Write([]byte(body))
	})
	mux.HandleFunc("/api/v1/repos/demo/reviews/"+id+"/ci", func(w http.ResponseWriter, r *http.Request) {
		t.Error("gs review ci --cancel asked for CI")
	})
	return mux
}

// On a lane, --cancel stops the runs, says the approval is withdrawn, and
// points at approving again.
func TestRunCICancelLane(t *testing.T) {
	mux := cancelServer(t, "R12", `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","ci_approval_withdrawn":true,"cancelled":[`+
		`{"run_id":7001,"name":"CI","workflow":".github/workflows/ci.yml","event":"push","branch":"gitstack/ci/R12","status":"in_progress","url":"https://github.com/acme/web/actions/runs/7001"},`+
		`{"name":"api","event":"review","branch":"@eve/fix","status":"queued","integration":"01JCI","kind":"buildkite","url":"https://buildkite.com/acme/api/builds/412"}]}`)
	cfg, _ := newStub(t, mux)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, CICancel: true, ReviewID: "R12", Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	want := "cancelled CI for R12 at 3f9c2a1, approval withdrawn\n" +
		"  CI cancelled https://github.com/acme/web/actions/runs/7001\n" +
		"  buildkite:api dropped https://buildkite.com/acme/api/builds/412\n" +
		"next: gs review ci R12 to approve it again\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// On a native review --cancel stops the runs; there is no approval to
// take back.
func TestRunCICancelNative(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"running", `{"review_id":"R4","tip_sha":"abcdef1234","cancelled":[{"name":"api","status":"running","kind":"buildkite","url":"https://buildkite.com/acme/api/builds/7"}]}`,
			"cancelled CI for R4 at abcdef1\n  buildkite:api cancelled https://buildkite.com/acme/api/builds/7\n"},
		{"nothing running", `{"review_id":"R4","tip_sha":"abcdef1234","cancelled":[]}`, "no CI running on R4 at abcdef1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := newStub(t, cancelServer(t, "R4", tc.body))
			var out bytes.Buffer
			if err := Run(context.Background(), cfg, Options{RepoName: "demo", CI: true, CICancel: true, ReviewID: "R4", Stdout: &out}); err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.want {
				t.Errorf("output:\n%s\nwant:\n%s", out.String(), tc.want)
			}
		})
	}
}

// --cancel --json prints the server's response.
func TestRunCICancelJSON(t *testing.T) {
	cfg, _ := newStub(t, cancelServer(t, "R12", `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","ci_approval_withdrawn":true,"cancelled":[]}`))
	var out bytes.Buffer
	opts := Options{RepoName: "demo", CI: true, CICancel: true, ReviewID: "R12", Stdout: &out}
	opts.Render.JSON = true
	if err := Run(context.Background(), cfg, opts); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != `{"review_id":"R12","tip_sha":"3f9c2a1b5d000000000000000000000000000000","ci_approval_withdrawn":true,"cancelled":[]}`+"\n" {
		t.Errorf("output = %q", got)
	}
}

// A land that would start the CI of a lane that changes CI setup files is
// refused as gs review ci refuses it: the warning and the files print,
// the refusal names the approval to give before submitting again, and
// the tip is recorded for --allow-ci-changes.
func TestRunSubmitCIFilesChanged(t *testing.T) {
	for _, stack := range []bool{false, true} {
		name := "review"
		if stack {
			name = "stack"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			mux := http.NewServeMux()
			path := "/api/v1/repos/demo/reviews/R12/land"
			if stack {
				path = "/api/v1/repos/demo/reviews/land_stack"
			}
			var req map[string]any
			mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
				json.NewDecoder(r.Body).Decode(&req)
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(ciFilesChangedBody))
			})
			cfg, _ := newStub(t, mux)
			var out bytes.Buffer
			opts := Options{RepoName: "demo", Submit: true, ReviewID: "R12", Stack: stack, Branch: "lane/x", Stdout: &out}
			err := Run(context.Background(), cfg, opts)
			if err == nil {
				t.Fatal("submit succeeded on a lane that changes CI files")
			}
			if _, ok := req["confirm_ci_files"]; ok {
				t.Errorf("land body %v confirms CI files", req)
			}
			wantOut := "warning: this review changes the CI you are about to run\n" +
				"  .github/workflows/ci.yml  +3\n" +
				"  .buildkite/pipeline.yml   +2 -1\n"
			if out.String() != wantOut {
				t.Errorf("output:\n%s\nwant:\n%s", out.String(), wantOut)
			}
			wantErr := "CI not approved; nothing landed\nnext: gs review diff R12, then gs review ci R12 --allow-ci-changes, then gs submit"
			if err.Error() != wantErr {
				t.Errorf("err = %q; want %q", err, wantErr)
			}
			if code := clierr.Code(err); code != "ci_files_changed" {
				t.Errorf("code = %q; want ci_files_changed", code)
			}
			if tip := ciShownTip(cfg.Server, "demo", "R12"); tip != "3f9c2a1b5d000000000000000000000000000000" {
				t.Errorf("recorded tip = %q; want the refusal's", tip)
			}
		})
	}
}
