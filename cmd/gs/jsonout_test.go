package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gs/push"
)

// A push that changed nothing says so even when the branch has a stack; it
// used to print nothing at all.
func TestPrintPushResult_UpToDateWithManifest(t *testing.T) {
	var buf bytes.Buffer
	printPushResult(plainRenderer(&buf), &push.Result{Branch: "feat", UpToDate: true}, false)
	if got, want := buf.String(), "branch feat already up to date\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	buf.Reset()
	printPushResult(plainRenderer(&buf), &push.Result{Branch: "feat", UpToDate: true, NoManifest: true}, false)
	if got, want := buf.String(), "branch feat already up to date\n"; got != want {
		t.Fatalf("no manifest: got %q want %q", got, want)
	}
}

func TestPushResultJSON(t *testing.T) {
	got := marshal(t, pushResultJSON(&push.Result{
		Branch: "feat",
		Patchsets: []push.Patchset{
			{ReviewID: "R1", Num: 2, Kind: "force_push", PushID: "P1"},
			{ReviewID: "R2", Num: 1, Kind: "initial", PushID: "P1"},
		},
	}))
	want := `{"branch":"feat","up_to_date":false,"patchsets":[{"review_id":"R1","num":2,"kind":"revised"},{"review_id":"R2","num":1,"kind":"initial"}]}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// A no-op push still has a patchsets array, never null.
	got = marshal(t, pushResultJSON(&push.Result{Branch: "feat", UpToDate: true}))
	if want := `{"branch":"feat","up_to_date":true,"patchsets":[]}`; got != want {
		t.Errorf("no-op: got %s want %s", got, want)
	}
}

func TestCommitJSONShape(t *testing.T) {
	plain := marshal(t, &commitJSON{SHA: "abc", ReviewID: "R3"})
	if want := `{"sha":"abc","review_id":"R3"}`; plain != want {
		t.Errorf("plain commit: got %s want %s", plain, want)
	}
	created := &commitJSON{SHA: "abc", ReviewID: "R4", createdReviewJSON: &createdReviewJSON{
		ReviewID: "R4", URL: "https://gitstack.sh/a/b/reviews/R4", Position: 2, Description: descriptionSet,
		Push: &pushJSON{Branch: "feat", Patchsets: []patchsetJSON{{ReviewID: "R4", Num: 1, Kind: "initial"}}},
	}}
	got := marshal(t, created)
	want := `{"sha":"abc","review_id":"R4","url":"https://gitstack.sh/a/b/reviews/R4","position":2,"description":"set","push":{"branch":"feat","up_to_date":false,"patchsets":[{"review_id":"R4","num":1,"kind":"initial"}]}}`
	if got != want {
		t.Errorf("commit --review:\ngot  %s\nwant %s", got, want)
	}
	deferred := marshal(t, &createdReviewJSON{ReviewID: "R5", URL: "u", Position: 1, PushDeferred: true})
	if want := `{"review_id":"R5","url":"u","position":1,"push_deferred":true}`; deferred != want {
		t.Errorf("deferred create: got %s want %s", deferred, want)
	}
}

// Under --json, whatever a command prints to os.Stdout lands on stderr and
// stdout holds only the document.
func TestStartJSONKeepsStdoutForTheDocument(t *testing.T) {
	dir := t.TempDir()
	stdout, err := os.Create(filepath.Join(dir, "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdout, stderr
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()

	cmd := &cli.Command{
		Name:  "gs",
		Flags: outputFlags(),
		Action: func(ctx context.Context, c *cli.Command) error {
			doc := startJSON(c)
			defer doc.done()
			fmt.Println("created R1 (position 1)")
			return emitJSON(doc, map[string]string{"review_id": "R1"})
		},
	}
	if err := cmd.Run(context.Background(), []string{"gs", "--json"}); err != nil {
		t.Fatal(err)
	}
	if os.Stdout != stdout {
		t.Error("os.Stdout was not restored")
	}
	out, _ := os.ReadFile(stdout.Name())
	errOut, _ := os.ReadFile(stderr.Name())
	if string(out) != `{"review_id":"R1"}`+"\n" {
		t.Errorf("stdout = %q; want only the document", out)
	}
	if string(errOut) != "created R1 (position 1)\n" {
		t.Errorf("stderr = %q; want the human line", errOut)
	}
}

func TestReadDescriptionFlags(t *testing.T) {
	file := filepath.Join(t.TempDir(), "desc.md")
	if err := os.WriteFile(file, []byte("\n# Why\n\nBecause.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var got string
		cmd := &cli.Command{
			Name:  "create",
			Flags: descriptionFlags(),
			Action: func(ctx context.Context, c *cli.Command) error {
				var err error
				got, err = readDescriptionFlags(c)
				return err
			},
		}
		err := cmd.Run(context.Background(), append([]string{"create"}, args...))
		return got, err
	}
	if got, err := run(); err != nil || got != "" {
		t.Errorf("no flags: %q, %v", got, err)
	}
	if got, err := run("--description", "  plain text  "); err != nil || got != "plain text" {
		t.Errorf("--description: %q, %v", got, err)
	}
	if got, err := run("--description-file", file); err != nil || got != "# Why\n\nBecause." {
		t.Errorf("--description-file: %q, %v", got, err)
	}
	if _, err := run("--description", "a", "--description-file", file); err == nil {
		t.Error("both flags: want an error")
	}
	if _, err := run("--description", "   "); err == nil {
		t.Error("empty description: want an error")
	}
	if _, err := run("--description-file", filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: err = %v", err)
	}
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
