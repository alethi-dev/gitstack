package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvTokenWinsOverProfile(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "https://gitstack.sh")
	writeProfile(t, home, "work", "https://work.example")
	SetProfileOverride("work")
	t.Setenv(TokenEnv, "env-tok")

	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != "env-tok" || cfg.Server != "https://work.example" {
		t.Errorf("cfg = {server %q, token %q}; want the env token on the selected profile's server", cfg.Server, cfg.Token)
	}
	if p.Name != "work" || p.Source != SourceTokenEnv {
		t.Errorf("profile = %+v; want work via GS_TOKEN", p)
	}
}

func TestEnvTokenWithServerNeedsNoProfile(t *testing.T) {
	setupProfileTest(t)
	t.Setenv(TokenEnv, "env-tok")
	t.Setenv(ServerEnv, "HTTPS://Headless.Example:443/")

	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://headless.example" || cfg.Token != "env-tok" {
		t.Errorf("cfg = {server %q, token %q}", cfg.Server, cfg.Token)
	}
	if p.Source != SourceTokenEnv {
		t.Errorf("source = %q; want GS_TOKEN", p.Source)
	}
}

func TestEnvTokenWithServerIgnoresBrokenSelector(t *testing.T) {
	setupProfileTest(t)
	t.Setenv(ProfileEnv, "ghost")
	t.Setenv(TokenEnv, "env-tok")
	t.Setenv(ServerEnv, "https://headless.example")
	cfg, _, err := LoadResolved()
	if err != nil {
		t.Fatalf("GS_TOKEN + GS_SERVER with a ghost GS_PROFILE: %v", err)
	}
	if cfg.Token != "env-tok" {
		t.Errorf("token = %q", cfg.Token)
	}
}

func TestEnvTokenWithoutServerErrors(t *testing.T) {
	t.Run("no profile", func(t *testing.T) {
		setupProfileTest(t)
		t.Setenv(TokenEnv, "secret-env-tok")
		_, _, err := LoadResolved()
		if err == nil || !strings.Contains(err.Error(), "GS_SERVER") {
			t.Fatalf("err = %v; want one naming GS_SERVER", err)
		}
		if strings.Contains(err.Error(), "secret-env-tok") {
			t.Errorf("error leaks the token: %v", err)
		}
	})
	t.Run("ghost profile", func(t *testing.T) {
		setupProfileTest(t)
		t.Setenv(ProfileEnv, "ghost")
		t.Setenv(TokenEnv, "env-tok")
		_, _, err := LoadResolved()
		if err == nil || !strings.Contains(err.Error(), "GS_SERVER") || !strings.Contains(err.Error(), "ghost") {
			t.Fatalf("err = %v; want one naming GS_SERVER and the ghost profile", err)
		}
	})
	t.Run("bad GS_SERVER", func(t *testing.T) {
		setupProfileTest(t)
		t.Setenv(TokenEnv, "env-tok")
		t.Setenv(ServerEnv, "not a url")
		if _, _, err := LoadResolved(); err == nil {
			t.Fatal("want an error for a GS_SERVER without scheme and host")
		}
	})
}

func TestEnvTokenKeepsCAFileOnlyForItsServer(t *testing.T) {
	home := setupProfileTest(t)
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "server = \"https://127.0.0.1:1\"\ntoken = \"t\"\nhandle = \"dev\"\nca_file = \"/ca.pem\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(TokenEnv, "env-tok")

	cfg, _, err := LoadResolved()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CAFile != "/ca.pem" || cfg.Handle != "" {
		t.Errorf("same server: ca_file %q handle %q; want /ca.pem and no handle", cfg.CAFile, cfg.Handle)
	}

	t.Setenv(ServerEnv, "https://elsewhere.example")
	cfg, _, err = LoadResolved()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CAFile != "" {
		t.Errorf("other server: ca_file = %q; want none", cfg.CAFile)
	}
}

func TestServerEnvAloneChangesNothing(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "https://gitstack.sh")
	t.Setenv(ServerEnv, "https://elsewhere.example")
	cfg, p, err := LoadResolved()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://gitstack.sh" || p.Source != SourceDefault {
		t.Errorf("GS_SERVER without GS_TOKEN: server %q source %q; want the profile's", cfg.Server, p.Source)
	}
}
