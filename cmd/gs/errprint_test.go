package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// rawErrPrint is a print of an error with %v: an error often carries the
// server's own words (a refusal's message, a name it sent), which may hold
// terminal control characters.
var rawErrPrint = regexp.MustCompile(`fmt\.(Fprintf|Printf)\(.*%v.*\berr\)\s*$`)

// Every error gs prints goes through render.Safe, as reportError does,
// so a server or a review's policy.star can't write escape sequences to
// the terminal.
func TestErrorPrintsAreEscaped(t *testing.T) {
	for _, root := range []string{".", "../../internal/gs"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if rawErrPrint.MatchString(line) {
					t.Errorf("%s:%d prints an error with %%v; use %%s and render.Safe(err.Error())", path, i+1)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
