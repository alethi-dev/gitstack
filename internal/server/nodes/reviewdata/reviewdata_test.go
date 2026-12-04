package reviewdatanode

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// openErr opens a review store handle on a fresh bare repo and returns the
// error Open gave.
func openErr(t *testing.T) error {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "bare.git")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	h, err := store.Open(context.Background(), store.Repo{ID: "01HV0000000000000000000REP", Bare: bare})
	if err == nil {
		h.Close()
	}
	return err
}

// A setting the server cannot use refuses review data on every repo, and
// the refusal goes when the server's context ends.
func TestConfigErrorRefusesEveryRepo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out := start(ctx, config.AppDBConfig{ConfigError: "GITSTACK_DATABASE_URL is not set"}, schemaver.Refuse)
	if out.Problem == "" || out.CatchupFailing != nil {
		t.Errorf("output = %+v", out)
	}
	err := openErr(t)
	if !errors.Is(err, store.ErrUnavailable) || !strings.Contains(err.Error(), "GITSTACK_DATABASE_URL") {
		t.Errorf("Open with a review data setting in error: err = %v, want ErrUnavailable naming the setting", err)
	}
	cancel()
	waitFor(t, func() bool { return !strings.Contains(openErr(t).Error(), "GITSTACK_DATABASE_URL") })
}

// A Postgres that does not answer starts anyway and refuses review data
// until it does; the RepoAdmin is installed beside the Chooser.
func TestPostgresDownRefusesEveryRepo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	out := start(ctx, config.AppDBConfig{DatabaseURL: "postgres://nobody@127.0.0.1:1/none?sslmode=disable"}, schemaver.Refuse)
	if out.Problem != "" || out.CatchupFailing == nil || out.RoundTrip == nil {
		t.Errorf("output = %+v", out)
	}
	if err := openErr(t); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("Open with Postgres down: err = %v, want ErrUnavailable", err)
	}
	if store.RepoAdmins() == nil {
		t.Error("no RepoAdmin installed")
	}
	cancel()
	waitFor(t, func() bool { return store.RepoAdmins() == nil })
}

// waitFor polls ok for a few seconds: the release runs on the context's
// AfterFunc goroutine.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the chooser was not released when the server's context ended")
}
