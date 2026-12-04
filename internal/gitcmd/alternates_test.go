package gitcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Alternates under folders whose names hold ':', '"' and '\' are each
// read as one entry: an object only they hold is found.
func TestAlternatesEnvQuotesOddPaths(t *testing.T) {
	ctx := context.Background()
	run := func(dir string, env []string, stdin string, args ...string) string {
		t.Helper()
		cmd := Command(ctx, Options{GitDir: dir, Env: env}, args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	var objects, blobs []string
	for i, name := range []string{`a:b`, `q"uote`, `back\slash:"all"`} {
		parent := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		repo := filepath.Join(parent, "vol.git")
		run("", nil, "", "init", "--quiet", "--bare", repo)
		blobs = append(blobs, run(repo, nil, name+string(rune('0'+i)), "hash-object", "-w", "--stdin"))
		objects = append(objects, filepath.Join(repo, "objects"))
	}
	reader := filepath.Join(t.TempDir(), "reader.git")
	run("", nil, "", "init", "--quiet", "--bare", reader)
	env := []string{AlternatesEnv(objects...)}
	for _, b := range blobs {
		run(reader, env, "", "cat-file", "-e", b)
	}
	// Unquoted, the first path splits at its ':' and its blob is missing.
	cmd := Command(ctx, Options{GitDir: reader, Env: []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + objects[0]}}, "cat-file", "-e", blobs[0])
	if cmd.Run() == nil {
		t.Fatal("an unquoted path with ':' was read as one alternate; the test proves nothing")
	}
}
