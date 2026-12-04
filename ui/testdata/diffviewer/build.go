// Package diffviewer constructs the shared diff-viewer test fixture: a bare
// git repo with a base commit and a "patchset 2" commit exercising every
// diff status the renderer must handle (added, modified, deleted, renamed,
// binary) plus a multi-hunk modification.
//
// Backend tests call Build to get the bare repo path + patchset tip/base
// SHAs; the per-file diff handler and parser are exercised against it. The
// frontend (Vitest) uses inline fixtures, not this on-disk repo.
package diffviewer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// Fixture is the handle Build returns: the on-disk bare repo plus the SHAs a
// diff endpoint needs to compute and ETag a per-file diff.
type Fixture struct {
	BareRepoPath    string
	BaseSHA         string
	BaseTreeSHA     string
	Patchset1TipSHA string // == BaseSHA (review opens against base)
	Patchset2TipSHA string
	FilesPatchset2  map[string]string // path → status (added|modified|deleted|renamed)
}

func Build(dir string) (*Fixture, error) {
	bare := filepath.Join(dir, "repo.git")
	work := filepath.Join(dir, "work")
	if err := run("", "git", "init", "--bare", bare); err != nil {
		return nil, err
	}
	if err := run("", "git", "init", work); err != nil {
		return nil, err
	}
	for _, kv := range [][2]string{{"user.email", "fx@example"}, {"user.name", "Fixture"}, {"commit.gpgsign", "false"}} {
		if err := run(work, "git", "config", kv[0], kv[1]); err != nil {
			return nil, err
		}
	}

	// Base commit.
	mustWrite(work, "modified.go", "package m\n\nfunc A() {}\n")
	mustWrite(work, "deleted.md", "# Doc\n\nWill be deleted.\n")
	mustWrite(work, "renamed_from.go", "package r\n\nfunc R() {}\n")
	mustWrite(work, "logo.png", string([]byte{0x89, 'P', 'N', 'G', 0, 1, 2, 3, 0, 0, 0, 0}))
	mustWrite(work, "multi_hunk.go", multiHunkBase())
	if err := run(work, "git", "add", "."); err != nil {
		return nil, err
	}
	if err := run(work, "git", "commit", "-m", "base"); err != nil {
		return nil, err
	}
	baseSHA, err := capture(work, "git", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	baseTree, err := capture(work, "git", "rev-parse", "HEAD^{tree}")
	if err != nil {
		return nil, err
	}

	// Patchset 2 — every status.
	mustWrite(work, "added.txt", "brand new\n")
	mustWrite(work, "modified.go", "package m\n\nfunc A() int { return 1 }\n")
	must(os.Remove(filepath.Join(work, "deleted.md")))
	must(os.Rename(filepath.Join(work, "renamed_from.go"), filepath.Join(work, "renamed_to.go")))
	mustWrite(work, "logo.png", string([]byte{0x89, 'P', 'N', 'G', 0, 9, 9, 9, 0, 0, 0, 0}))
	mustWrite(work, "multi_hunk.go", multiHunkChanged())
	if err := run(work, "git", "add", "-A"); err != nil {
		return nil, err
	}
	if err := run(work, "git", "commit", "-m", "patchset 2"); err != nil {
		return nil, err
	}
	ps2, err := capture(work, "git", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}

	if err := run(work, "git", "push", bare, "HEAD:refs/heads/feat/fx"); err != nil {
		return nil, err
	}

	return &Fixture{
		BareRepoPath:    bare,
		BaseSHA:         baseSHA,
		BaseTreeSHA:     baseTree,
		Patchset1TipSHA: baseSHA,
		Patchset2TipSHA: ps2,
		FilesPatchset2: map[string]string{
			"added.txt":     "added",
			"modified.go":   "modified",
			"deleted.md":    "deleted",
			"renamed_to.go": "renamed",
			"logo.png":      "modified",
			"multi_hunk.go": "modified",
		},
	}, nil
}

func multiHunkBase() string {
	return "package mh\n\nfunc One() {}\nfunc Two() {}\nfunc Three() {}\n" +
		"// spacer 1\n// spacer 2\n// spacer 3\n// spacer 4\n// spacer 5\n" +
		"func Four() {}\nfunc Five() {}\nfunc Six() {}\n"
}

func multiHunkChanged() string {
	return "package mh\n\nfunc One() int { return 1 }\nfunc Two() {}\nfunc Three() {}\n" +
		"// spacer 1\n// spacer 2\n// spacer 3\n// spacer 4\n// spacer 5\n" +
		"func Four() int { return 4 }\nfunc Five() {}\nfunc Six() {}\n"
}

func mustWrite(dir, name, body string) {
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		panic(err)
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func run(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %v\n%s", name, args, err, out)
	}
	return nil
}

func capture(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(trimNewline(out)), nil
}

func trimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
