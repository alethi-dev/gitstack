//go:build mage

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestJudgeSandboxRemains(t *testing.T) {
	dir := t.TempDir()
	env := func(name string, port int) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("GITSTACK_LISTEN=\"127.0.0.1:"+strconv.Itoa(port)+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	liveEnv := env("live.env", 21000)
	otherClone := env("other.env", 22000)
	moved := env("moved.env", 23999)
	live := map[int]string{21000: liveEnv}
	free := func(port int) bool { return port != 25000 }

	for _, tc := range []struct {
		name string
		r    sandboxRemains
		gone bool
		why  string
	}{
		{"a worktree's env file names it", sandboxRemains{port: 21000, db: "gitstack_sandbox_21000"}, false, liveEnv},
		{"its database's recorded env file names it", sandboxRemains{port: 22000, dbOwner: otherClone}, false, "which its database records"},
		{"clients are connected", sandboxRemains{port: 24000, db: "gitstack_sandbox_24000", dbClients: 2}, false, "2 clients"},
		{"something listens on it", sandboxRemains{port: 25000, profiles: []string{"sandbox-25000-dev"}}, false, "listens"},
		{"no env file names it", sandboxRemains{port: 26000, profiles: []string{"sandbox-26000-dev"}}, true, "no worktree's env file"},
		{"its recorded env file is gone", sandboxRemains{port: 27000, dbOwner: filepath.Join(dir, "gone.env")}, true, "gone.env is gone"},
		{"its recorded env file names another port", sandboxRemains{port: 23000, dbOwner: moved}, true, "names port 23999 now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gone, why := judgeSandboxRemains(tc.r, live, free)
			if gone != tc.gone || !strings.Contains(why, tc.why) {
				t.Errorf("judgeSandboxRemains = %v, %q; want %v, containing %q", gone, why, tc.gone, tc.why)
			}
		})
	}
}
