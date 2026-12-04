package repostate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
)

// A bisect in progress (BISECT_START in the git dir) must refuse write
// verbs with the bisect's own way out, naming where it started.
func TestDetectBisectBannerNamesBisectReset(t *testing.T) {
	wd := initRepoWithCommit(t)
	gd, err := gsstate.ResolveGitDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gd, "BISECT_START"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Bisecting || !s.Any() {
		t.Fatalf("Bisecting = %v, Any = %v; want both true", s.Bisecting, s.Any())
	}
	err = s.MustBeClean()
	var rec *Recovery
	if err == nil || !errors.As(err, &rec) {
		t.Fatalf("MustBeClean = %v; want a *Recovery", err)
	}
	if rec.Code != "bisect_in_progress" || !strings.HasPrefix(rec.Msg, "bisect in progress (started on feature)") || !strings.HasPrefix(rec.Next, "gs bisect reset") {
		t.Fatalf("recovery = %+v; want bisect_in_progress naming feature and gs bisect reset", rec)
	}
}
