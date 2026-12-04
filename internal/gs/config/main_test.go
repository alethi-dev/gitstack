package config

import (
	"os"
	"testing"
)

// TestMain runs the tests outside any repository: profile selection reads
// the working directory's repo (its pin, its origin), and the tests'
// profiles are not this checkout's. Tests that want a repository make one
// and chdir into it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gs-config-test-")
	if err != nil {
		panic(err)
	}
	if err := os.Chdir(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
