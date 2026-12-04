//go:build mage

package main

import (
	"reflect"
	"testing"
	"time"
)

func TestParseDeployArgs(t *testing.T) {
	tests := []struct {
		args    []string
		want    deployArgs
		help    bool
		wantErr bool
	}{
		{nil, deployArgs{}, false, false},
		{[]string{"abc123"}, deployArgs{sha: "abc123"}, false, false},
		{[]string{"abc123", "--rollback"}, deployArgs{sha: "abc123", rollback: true}, false, false},
		{[]string{"--rollback", "abc123"}, deployArgs{sha: "abc123", rollback: true}, false, false},
		{[]string{"--rollback"}, deployArgs{rollback: true}, false, false},
		{[]string{"--skip-config-check", "abc123"}, deployArgs{sha: "abc123", skipConfigCheck: true}, false, false},
		{[]string{"help"}, deployArgs{}, true, false},
		{[]string{"--force"}, deployArgs{}, false, true},
		{[]string{"abc", "def"}, deployArgs{}, false, true},
	}
	for _, tt := range tests {
		got, help, err := parseDeployArgs(tt.args)
		if (err != nil) != tt.wantErr || help != tt.help || (!tt.wantErr && got != tt.want) {
			t.Errorf("parseDeployArgs(%q) = %+v, %v, %v; want %+v, help %v, err %v", tt.args, got, help, err, tt.want, tt.help, tt.wantErr)
		}
	}
}

func TestDeployWorkflowArgs(t *testing.T) {
	got := deployArgs{sha: "abc123", rollback: true}.workflowArgs()
	want := []string{"workflow", "run", "deploy", "-R", "alethi-dev/gitstack", "--ref", "main", "-f", "sha=abc123", "-f", "rollback=true",
		"-f", "skip_config_check=false"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("workflowArgs = %q, want %q", got, want)
	}
	if got := (deployArgs{}).workflowArgs(); got[8] != "sha=" || got[10] != "rollback=false" {
		t.Fatalf("defaults: %q", got)
	}
}

func TestNewestSince(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	runs := []dispatchedRun{
		{ID: 1, CreatedAt: t0.Add(-time.Minute)},
		{ID: 2, CreatedAt: t0.Add(5 * time.Second)},
		{ID: 3, CreatedAt: t0.Add(2 * time.Second)},
	}
	if id, ok := newestSince(runs, t0); !ok || id != 2 {
		t.Fatalf("newestSince = %d, %v; want 2", id, ok)
	}
	if _, ok := newestSince(runs[:1], t0); ok {
		t.Fatal("a run from before the dispatch must not match")
	}
}

func TestProdBuildCommit(t *testing.T) {
	for version, want := range map[string]string{
		"2026.10.18-076b461":                      "076b461",
		"2026.10.18-076b4610f49ba287fa3bb0bded34": "076b4610f49ba287fa3bb0bded34",
		"0.12.0+2026.11.01.076b461":               "076b461",
		"0.12.0-rc.1+2026.11.01.076b461":          "076b461",
	} {
		if got, err := prodBuildCommit(version); err != nil || got != want {
			t.Errorf("prodBuildCommit(%q) = %q, %v; want %q", version, got, err, want)
		}
	}
	for _, version := range []string{"", "dev", "2026.10.18", "2026.10.18-076b46", "2026.10.18-NOTHEX1", "0.12.0", "0.12.0+2026.11.01", "0.12.0+2026.11.01.NOTHEX1"} {
		if got, err := prodBuildCommit(version); err == nil {
			t.Errorf("prodBuildCommit(%q) = %q; want an error", version, got)
		}
	}
}
