package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// history is an origin repo and a clone of it. Origin's main is
// c1-c2-c3; a side branch forks from c2 with commit s1. The clone was made
// at c3, before any commit a test adds to origin afterwards.
type history struct {
	origin, clone string
	c1, c2, c3    string
	s1            string
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, msg string) string {
	t.Helper()
	gitT(t, dir, "commit", "--quiet", "--allow-empty", "-m", msg)
	return gitT(t, dir, "rev-parse", "HEAD")
}

func newHistory(t *testing.T) history {
	t.Helper()
	// Keep the developer's own git config out of the fixture.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	h := history{origin: filepath.Join(root, "origin"), clone: filepath.Join(root, "clone")}
	gitT(t, root, "init", "--quiet", "--initial-branch=main", h.origin)
	h.c1 = commit(t, h.origin, "c1")
	h.c2 = commit(t, h.origin, "c2")
	gitT(t, h.origin, "switch", "--quiet", "-c", "side")
	h.s1 = commit(t, h.origin, "s1")
	gitT(t, h.origin, "switch", "--quiet", "main")
	h.c3 = commit(t, h.origin, "c3")
	gitT(t, root, "clone", "--quiet", "--no-single-branch", h.origin, h.clone)
	return h
}

func prodAt(sha string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return sha, nil }
}

// ciPassedFor reports a passing ci run for the listed commits only.
func ciPassedFor(shas ...string) func(context.Context, string) (bool, error) {
	return func(_ context.Context, sha string) (bool, error) {
		for _, s := range shas {
			if s == sha {
				return true, nil
			}
		}
		return false, nil
	}
}

func TestGather(t *testing.T) {
	h := newHistory(t)
	ctx := context.Background()
	repo := Repo{Dir: h.clone, Remote: "origin", Branch: "main"}
	// c4 lands after the clone was made: Gather has to fetch to see it.
	c4 := commit(t, h.origin, "c4")
	// A commit that exists nowhere in the clone, as a hand deploy of
	// another repository's commit would leave behind.
	stranger := "abcdefabcdefabcdefabcdefabcdefabcdefabcd"

	tests := []struct {
		name    string
		target  string
		prod    string
		want    Facts
		wantErr string
	}{
		{"tip, prod behind", c4, h.c2, Facts{Target: c4, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: h.c2, ProdInRepo: true, ProdBehind: true}, ""},
		{"empty target means the tip", "", h.c3, Facts{Target: c4, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: h.c3, ProdInRepo: true, ProdBehind: true}, ""},
		{"no longer the tip", h.c3, h.c2, Facts{Target: h.c3, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: h.c2, ProdInRepo: true, ProdBehind: true}, ""},
		{"prod ahead of target", h.c2, h.c3, Facts{Target: h.c2, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: h.c3, ProdInRepo: true}, ""},
		{"prod on a side branch", c4, h.s1, Facts{Target: c4, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: h.s1, ProdInRepo: true}, ""},
		{"target off main", h.s1, h.c1, Facts{Target: h.s1, MainTip: c4, Prod: h.c1, ProdInRepo: true, ProdBehind: true}, ""},
		{"prod unknown to the clone", c4, stranger, Facts{Target: c4, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: stranger}, ""},
		{"no prod deployment", c4, "", Facts{Target: c4, MainTip: c4, TargetInMain: true, CIPassed: true}, ""},
		{"short target", c4[:10], h.c2, Facts{Target: c4, MainTip: c4, TargetInMain: true, CIPassed: true, Prod: h.c2, ProdInRepo: true, ProdBehind: true}, ""},
		{"main commit without a passing ci run", h.c1, "", Facts{Target: h.c1, MainTip: c4, TargetInMain: true}, ""},
		{"unknown target", stranger, h.c2, Facts{}, "not a commit"},
		{"option-like target", "--all", h.c2, Facts{}, "not a commit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Gather(ctx, repo, prodAt(tt.prod), ciPassedFor(h.c2, h.c3, c4, h.s1), tt.target, false)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("facts\n got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

// Asked for main's tip, Gather follows main when a land cancels the tip's
// CI: it deploys the newer tip once that one passes. A commit asked for by
// name is never swapped for another.
func TestGatherFollowsTheTip(t *testing.T) {
	h := newHistory(t)
	ctx := context.Background()
	repo := Repo{Dir: h.clone, Remote: "origin", Branch: "main"}
	var c5 string
	// h.c3 is the tip; while its CI "runs", c5 lands and cancels it.
	ci := func(_ context.Context, sha string) (bool, error) {
		if sha == h.c3 && c5 == "" {
			c5 = commit(t, h.origin, "c5")
		}
		return sha == c5, nil
	}
	f, err := Gather(ctx, repo, prodAt(h.c2), ci, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if f.Target != c5 || !f.CIPassed || len(f.Passed) != 1 || f.Passed[0] != h.c3 {
		t.Fatalf("followed: %+v, want target c5 with c3 passed", f)
	}

	// The same land, but h.c3 named: it stays the target and refuses.
	h = newHistory(t)
	repo = Repo{Dir: h.clone, Remote: "origin", Branch: "main"}
	c5 = ""
	f, err = Gather(ctx, repo, prodAt(h.c2), ci, h.c3, false)
	if err != nil {
		t.Fatal(err)
	}
	if f.Target != h.c3 || f.CIPassed || len(f.Passed) != 0 {
		t.Fatalf("named: %+v, want target c3 without a passing ci", f)
	}

	// The tip's CI failed and main did not move: nothing to follow.
	h = newHistory(t)
	repo = Repo{Dir: h.clone, Remote: "origin", Branch: "main"}
	f, err = Gather(ctx, repo, prodAt(h.c2), ciPassedFor(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if f.Target != h.c3 || f.CIPassed || len(f.Passed) != 0 {
		t.Fatalf("red tip: %+v, want target c3, refused", f)
	}
}

func TestGatherUnshallows(t *testing.T) {
	h := newHistory(t)
	shallow := filepath.Join(t.TempDir(), "shallow")
	gitT(t, h.clone, "clone", "--quiet", "--depth=1", "file://"+h.origin, shallow)
	repo := Repo{Dir: shallow, Remote: "origin", Branch: "main"}
	f, err := Gather(context.Background(), repo, prodAt(h.c1), ciPassedFor(), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !f.ProdInRepo || !f.ProdBehind {
		t.Fatalf("a shallow clone must be deepened before the ancestry check: %+v", f)
	}
}
