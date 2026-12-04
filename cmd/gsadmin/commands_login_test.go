package main

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
)

func TestPersistEnvTokenNewEnvSeedsDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	file := &config.File{}

	if _, err := persistEnvToken(file, "prod", "https://gitstack.sh", "tok"); err != nil {
		t.Fatalf("persistEnvToken: %v", err)
	}

	reloaded, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if reloaded.DefaultEnv != "prod" {
		t.Errorf("default_env = %q; want prod", reloaded.DefaultEnv)
	}
	got := reloaded.Envs["prod"]
	if got.Server != "https://gitstack.sh" || got.Token != "tok" {
		t.Errorf("env prod = %+v; want server+token set", got)
	}
}

func TestPersistEnvTokenPreservesOtherFields(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	file := &config.File{
		DefaultEnv: "dev",
		Envs: map[string]config.Env{
			"prod": {CAFile: "/ca.pem", PostHogProject: "42", PostHogKey: "phx"},
		},
	}

	if _, err := persistEnvToken(file, "prod", "https://gitstack.sh", "tok2"); err != nil {
		t.Fatalf("persistEnvToken: %v", err)
	}

	reloaded, _ := config.Load()
	got := reloaded.Envs["prod"]
	if got.CAFile != "/ca.pem" || got.PostHogProject != "42" || got.PostHogKey != "phx" {
		t.Errorf("other fields not preserved: %+v", got)
	}
	if got.Token != "tok2" {
		t.Errorf("token = %q; want tok2", got.Token)
	}
	if reloaded.DefaultEnv != "dev" {
		t.Errorf("default_env changed to %q; want dev preserved", reloaded.DefaultEnv)
	}
}
