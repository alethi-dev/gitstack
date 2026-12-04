package review

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestSyncManifestFromServerWritesPopulated(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	want := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("a", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R5", TipSHA: strings.Repeat("a", 40)}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"manifest": want,
			"reviews":  []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	if got.BranchTip != want.BranchTip || got.Reviews[0].ReviewID != "R5" {
		t.Errorf("got = %+v", got)
	}
}

func TestSyncManifestFromServerClearsNull(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	// Seed a manifest that should be cleared.
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("a", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)}},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	// The manifest was pushed before the last review landed; without the
	// mirror ref this would read as an unpushed carve, which sync keeps.
	writeMirrorRef(t, wd, seed)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/demo/branches/feat/manifest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"manifest": nil,
			"reviews":  []any{},
		})
	})
	cfg, _ := newStub(t, mux)
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err != nil {
		t.Fatal(err)
	}
	if _, err := manifest.Load(wd); err != manifest.ErrNotFound {
		t.Errorf("manifest should be cleared, got err = %v", err)
	}
}

func TestSyncManifestFromServerNetworkErrorPreservesLocal(t *testing.T) {
	wd, _ := gitRepoFixture(t)
	seed := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("a", 40),
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)}},
	}
	if err := manifest.Save(wd, seed); err != nil {
		t.Fatal(err)
	}
	// Point at a closed server to force a transport error.
	cfg := &config.Config{Server: "http://127.0.0.1:1", Token: "tok"}
	c := &client{cfg: cfg}
	if err := syncManifestFromServer(context.Background(), c, wd, "demo", "feat"); err == nil {
		t.Fatal("expected network error")
	}
	got, err := manifest.Load(wd)
	if err != nil {
		t.Fatalf("local manifest disappeared: %v", err)
	}
	if got.Reviews[0].ReviewID != "R1" {
		t.Errorf("local manifest mutated: %+v", got)
	}
}
