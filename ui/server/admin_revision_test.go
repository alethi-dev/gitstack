package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// stampBuild sets the link-time build stamp for one test. Tests that call it
// must not run in parallel: the stamp is a package global.
func stampBuild(t *testing.T, version, commit, date string) {
	t.Helper()
	v, c, d := buildinfo.Version, buildinfo.Commit, buildinfo.Date
	buildinfo.Version, buildinfo.Commit, buildinfo.Date = version, commit, date
	t.Cleanup(func() { buildinfo.Version, buildinfo.Commit, buildinfo.Date = v, c, d })
}

func TestAdminRevisionPrefersStampedBuildID(t *testing.T) {
	stampBuild(t, "2026.10.02-01ad601", "01ad6017aaaabbbbccccddddeeeeffff00001111", "2026-10-02T16:04:00Z")
	s := &Server{opts: Options{AdminDeployCommit: "ffffffffffffffffffff"}}
	if got, want := s.adminRevision(), "2026.10.02-01ad601"; got != want {
		t.Errorf("adminRevision = %q, want %q", got, want)
	}
	rev, built, modified := buildVCSInfo()
	if rev != "01ad6017aaaa" || built != "2026-10-02T16:04:00Z" || modified != "" {
		t.Errorf("buildVCSInfo = %q, %q, %q; want the stamped commit and date", rev, built, modified)
	}
}

func TestAdminRevisionUnstampedFallsBack(t *testing.T) {
	stampBuild(t, "dev", "unknown", "unknown")
	s := &Server{opts: Options{AdminDeployCommit: "0123456789abcdef"}}
	got := s.adminRevision()
	// A test binary may or may not carry VCS info; either way it is never
	// the build ID and never empty.
	if got == "" || got == "dev" {
		t.Errorf("adminRevision = %q, want a VCS revision or the deploy commit", got)
	}
}
