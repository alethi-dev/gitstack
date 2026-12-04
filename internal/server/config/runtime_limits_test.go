package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// limitsTestEnv points the runtime loader at a throwaway data dir with the
// required secret key set, so limits-focused tests only add their own vars.
func limitsTestEnv(t *testing.T) {
	t.Helper()
	clearRuntimeEnv(t)
	t.Setenv("GITSTACK_STORAGE_SCRATCH", filepath.Join(t.TempDir(), "data"))
	t.Setenv("GITSTACK_SECRET_KEY", "limits-test-key")
}

func TestRuntimeLimitsDefaultUncapped(t *testing.T) {
	limitsTestEnv(t)
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Config.Limits.MaxPackBytes != 0 {
		t.Errorf("MaxPackBytes = %d; want 0 (unlimited by default)", rt.Config.Limits.MaxPackBytes)
	}
	if rt.Config.Limits.MaxRepoBytes != 0 {
		t.Errorf("MaxRepoBytes = %d; want 0 (unlimited by default)", rt.Config.Limits.MaxRepoBytes)
	}
}

func TestRuntimeLimitsParseSizes(t *testing.T) {
	limitsTestEnv(t)
	t.Setenv("GITSTACK_MAX_PACK_BYTES", "1GiB")
	t.Setenv("GITSTACK_MAX_REPO_BYTES", "10G")
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Config.Limits.MaxPackBytes != 1<<30 {
		t.Errorf("MaxPackBytes = %d; want %d", rt.Config.Limits.MaxPackBytes, int64(1<<30))
	}
	if rt.Config.Limits.MaxRepoBytes != 10<<30 {
		t.Errorf("MaxRepoBytes = %d; want %d", rt.Config.Limits.MaxRepoBytes, int64(10<<30))
	}
}

func TestRuntimeMinFreeDefaultsOn(t *testing.T) {
	limitsTestEnv(t)
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Config.Limits.MinFreeBytes != 512<<20 {
		t.Errorf("MinFreeBytes = %d; want the 512 MiB default", rt.Config.Limits.MinFreeBytes)
	}
}

func TestRuntimeMinFreeExplicitZeroDisables(t *testing.T) {
	limitsTestEnv(t)
	t.Setenv("GITSTACK_MIN_FREE_BYTES", "0")
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Config.Limits.MinFreeBytes != 0 {
		t.Errorf("MinFreeBytes = %d; want 0 (explicitly disabled)", rt.Config.Limits.MinFreeBytes)
	}
}

func TestRuntimeMinFreeParsesSize(t *testing.T) {
	limitsTestEnv(t)
	t.Setenv("GITSTACK_MIN_FREE_BYTES", "2GiB")
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if rt.Config.Limits.MinFreeBytes != 2<<30 {
		t.Errorf("MinFreeBytes = %d; want %d", rt.Config.Limits.MinFreeBytes, int64(2<<30))
	}
}

func TestRuntimeLimitsRejectBadSize(t *testing.T) {
	limitsTestEnv(t)
	t.Setenv("GITSTACK_MAX_PACK_BYTES", "huge")
	if _, err := LoadRuntime(); err == nil {
		t.Fatal("LoadRuntime: want error for unparseable GITSTACK_MAX_PACK_BYTES, got nil")
	} else if !strings.Contains(err.Error(), "GITSTACK_MAX_PACK_BYTES") {
		t.Errorf("error %q does not name GITSTACK_MAX_PACK_BYTES", err)
	}
}

// The lane caps default on; an explicit 0 turns one off.
func TestRuntimeLaneCapsDefaultOn(t *testing.T) {
	limitsTestEnv(t)
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	l := rt.Config.Limits
	if l.LaneMaxBytes != 50<<20 || l.LaneMaxPushBytes != 10<<20 || l.LaneMaxStacks != 10 {
		t.Errorf("lane caps = %d bytes, %d per push, %d stacks; want 50 MiB, 10 MiB, 10", l.LaneMaxBytes, l.LaneMaxPushBytes, l.LaneMaxStacks)
	}
	if l.NewAccountDailyPushes != 20 || l.NewAccountDailyComments != 20 {
		t.Errorf("new-account caps = %d pushes, %d comments; want 20, 20", l.NewAccountDailyPushes, l.NewAccountDailyComments)
	}
}

func TestRuntimeLaneCapsParseAndDisable(t *testing.T) {
	limitsTestEnv(t)
	t.Setenv("GITSTACK_LANE_MAX_BYTES", "1GiB")
	t.Setenv("GITSTACK_LANE_MAX_PUSH_BYTES", "0")
	t.Setenv("GITSTACK_LANE_MAX_STACKS", "3")
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	l := rt.Config.Limits
	if l.LaneMaxBytes != 1<<30 || l.LaneMaxPushBytes != 0 || l.LaneMaxStacks != 3 {
		t.Errorf("lane caps = %d, %d, %d; want 1 GiB, 0, 3", l.LaneMaxBytes, l.LaneMaxPushBytes, l.LaneMaxStacks)
	}
	t.Setenv("GITSTACK_LANE_MAX_STACKS", "-1")
	if _, err := LoadRuntime(); err == nil || !strings.Contains(err.Error(), "GITSTACK_LANE_MAX_STACKS") {
		t.Errorf("negative stack cap: err = %v; want one naming GITSTACK_LANE_MAX_STACKS", err)
	}
}

func TestRuntimeNewAccountCapsParse(t *testing.T) {
	limitsTestEnv(t)
	t.Setenv("GITSTACK_NEW_ACCOUNT_DAILY_PUSHES", "0")
	t.Setenv("GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS", "5")
	rt, err := LoadRuntime()
	if err != nil {
		t.Fatalf("LoadRuntime: %v", err)
	}
	if l := rt.Config.Limits; l.NewAccountDailyPushes != 0 || l.NewAccountDailyComments != 5 {
		t.Errorf("new-account caps = %d, %d; want 0, 5", l.NewAccountDailyPushes, l.NewAccountDailyComments)
	}
	t.Setenv("GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS", "many")
	if _, err := LoadRuntime(); err == nil || !strings.Contains(err.Error(), "GITSTACK_NEW_ACCOUNT_DAILY_COMMENTS") {
		t.Errorf("bad count: err = %v", err)
	}
}
