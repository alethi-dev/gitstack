package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveDefaultEnv(t *testing.T) {
	f := &File{
		DefaultEnv: "prod",
		Envs: map[string]Env{
			"prod": {Server: "https://gitstack.sh"},
			"dev":  {Server: "http://localhost:8080"},
		},
	}
	name, env, err := f.Resolve("")
	if err != nil {
		t.Fatalf("Resolve(\"\"): %v", err)
	}
	if name != "prod" || env.Server != "https://gitstack.sh" {
		t.Fatalf("got name=%q server=%q; want prod/https://gitstack.sh", name, env.Server)
	}
}

func TestResolveExplicitOverridesDefault(t *testing.T) {
	f := &File{
		DefaultEnv: "prod",
		Envs:       map[string]Env{"prod": {Server: "p"}, "dev": {Server: "d"}},
	}
	name, env, err := f.Resolve("dev")
	if err != nil {
		t.Fatalf("Resolve(dev): %v", err)
	}
	if name != "dev" || env.Server != "d" {
		t.Fatalf("got %q/%q; want dev/d", name, env.Server)
	}
}

func TestResolveSingleEnvNoDefault(t *testing.T) {
	f := &File{Envs: map[string]Env{"only": {Server: "x"}}}
	name, _, err := f.Resolve("")
	if err != nil {
		t.Fatalf("Resolve single: %v", err)
	}
	if name != "only" {
		t.Fatalf("got %q; want only", name)
	}
}

func TestResolveAmbiguousNoDefault(t *testing.T) {
	f := &File{Envs: map[string]Env{"a": {}, "b": {}}}
	if _, _, err := f.Resolve(""); err == nil {
		t.Fatal("expected error for ambiguous env with no default")
	}
}

func TestResolveUnknownNameListsAvailable(t *testing.T) {
	f := &File{Envs: map[string]Env{"prod": {}, "dev": {}}}
	_, _, err := f.Resolve("staging")
	if err == nil {
		t.Fatal("expected error for unknown env")
	}
	if !strings.Contains(err.Error(), "dev") || !strings.Contains(err.Error(), "prod") {
		t.Fatalf("error should list available envs; got %v", err)
	}
}

func TestResolveEmptyFile(t *testing.T) {
	f := &File{Envs: map[string]Env{}}
	if _, _, err := f.Resolve(""); err == nil {
		t.Fatal("expected error for empty config")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg", "config.toml")
	t.Setenv(PathEnv, p)
	in := &File{
		DefaultEnv: "dev",
		Envs: map[string]Env{
			"dev": {
				Server:         "http://localhost:8080",
				Token:          "tok",
				PostHogProject: "123",
				PostHogKey:     "phx_secret",
			},
		},
	}
	if err := Save(in); err != nil {
		t.Fatalf("Save: %v", err)
	}
	out, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if out.DefaultEnv != "dev" {
		t.Errorf("DefaultEnv = %q, want dev", out.DefaultEnv)
	}
	if got, want := out.Envs["dev"], in.Envs["dev"]; got != want {
		t.Errorf("Envs[dev] = %+v, want %+v", got, want)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat %s: %v", p, err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("config mode = %o, want 600", perm)
	}
}
