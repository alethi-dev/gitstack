package refstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// The pause: set once (a second pause keeps the first), cleared by a
// resume that returns what it cleared; and the purge refuses in its own
// transaction while it stands. Its own database: the pause is per
// database.
func TestDeletePause(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if p, err := s.DeletesPause(ctx); err != nil || p.Paused {
		t.Fatalf("fresh: %+v %v", p, err)
	}
	if _, err := s.PauseDeletes(ctx, "", "why"); err == nil {
		t.Fatal("a pause with no author")
	}
	p, err := s.PauseDeletes(ctx, "ops", "a look")
	if err != nil || !p.Paused || p.By != "ops" || p.Reason != "a look" || p.At.IsZero() {
		t.Fatalf("pause: %+v %v", p, err)
	}
	if p, _ := s.PauseDeletes(ctx, "dev", "another"); p.By != "ops" || p.Reason != "a look" {
		t.Fatalf("a second pause replaced the first: %+v", p)
	}

	repo := newRepo(t, s)
	if err := s.MarkDeleted(ctx, repo); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := s.Purge(ctx, repo, time.Microsecond); !errors.Is(err, ErrDeletesPaused) {
		t.Fatalf("purge while paused: %v", err)
	}

	was, err := s.ResumeDeletes(ctx)
	if err != nil || !was.Paused || was.By != "ops" {
		t.Fatalf("resume: %+v %v", was, err)
	}
	if p, _ := s.DeletesPause(ctx); p.Paused || p.By != "" {
		t.Fatalf("after the resume: %+v", p)
	}
	if was, _ := s.ResumeDeletes(ctx); was.Paused {
		t.Fatal("a second resume found a pause")
	}
	if err := s.Purge(ctx, repo, time.Microsecond); err != nil {
		t.Fatalf("purge after the resume: %v", err)
	}
}
