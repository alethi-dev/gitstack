package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The storage core is the only storage: it needs both URLs and settings
// it can read. A setting it cannot use is named in ConfigError (deletes
// included, so they never run on settings in doubt), which stops the
// server.
func TestStorageFromEnv(t *testing.T) {
	core := func(raw envRuntime) envRuntime {
		raw.StorageDatabaseURL, raw.StorageObjStore = "postgres://x", "file:///b"
		return raw
	}
	on := StorageConfig{DatabaseURL: "postgres://x", ObjStore: "file:///b", CacheBudgetPercent: DefaultCacheBudgetPercent}
	with := func(f func(*StorageConfig)) StorageConfig {
		c := on
		f(&c)
		return c
	}
	for _, tc := range []struct {
		name string
		raw  envRuntime
		want StorageConfig
		// configErr and warning are substrings of ConfigError and
		// Warning; want is then ignored when configErr is set.
		configErr string
		warning   string
	}{
		{name: "both URLs", raw: core(envRuntime{}), want: on},
		{name: "a delete age", raw: core(envRuntime{StorageDeleteAge: "1440h"}),
			want: with(func(c *StorageConfig) { c.DeleteAge = 60 * 24 * time.Hour })},
		{name: "a keyword=value database string", raw: envRuntime{StorageDatabaseURL: "host=db user=u", StorageObjStore: "s3://bucket/p/"},
			want: StorageConfig{DatabaseURL: "host=db user=u", ObjStore: "s3://bucket/p/", CacheBudgetPercent: DefaultCacheBudgetPercent}},

		// A setting the core cannot use stops it.
		{name: "no bucket", raw: envRuntime{StorageDatabaseURL: "postgres://x"}, configErr: "the storage core needs GITSTACK_DATABASE_URL and GITSTACK_OBJSTORE; GITSTACK_OBJSTORE is not set"},
		{name: "neither URL", raw: envRuntime{}, configErr: "GITSTACK_DATABASE_URL and GITSTACK_OBJSTORE is not set"},
		{name: "a database URL of another kind", raw: envRuntime{StorageDatabaseURL: "mysql://u:secret@h/db", StorageObjStore: "file:///b"}, configErr: "GITSTACK_DATABASE_URL is not a postgres:// URL"},
		{name: "a database string that is neither", raw: envRuntime{StorageDatabaseURL: "secret", StorageObjStore: "file:///b"}, configErr: "GITSTACK_DATABASE_URL is neither"},
		{name: "a bucket URL of another kind", raw: envRuntime{StorageDatabaseURL: "postgres://x", StorageObjStore: "gs://b"}, configErr: "GITSTACK_OBJSTORE is not"},
		{name: "an s3 URL with no bucket", raw: envRuntime{StorageDatabaseURL: "postgres://x", StorageObjStore: "s3:///p"}, configErr: "GITSTACK_OBJSTORE is not"},
		{name: "a relative file URL", raw: envRuntime{StorageDatabaseURL: "postgres://x", StorageObjStore: "file://host/b"}, configErr: "GITSTACK_OBJSTORE is not"},
		{name: "a delete age under the minimum", raw: core(envRuntime{StorageDeleteAge: "1h"}), configErr: "under the 1080h0m0s minimum"},
		{name: "a negative delete age", raw: core(envRuntime{StorageDeleteAge: "-1h", DevAuth: true}), configErr: "under the"},
		{name: "a delete age that does not parse", raw: core(envRuntime{StorageDeleteAge: "45 days"}), configErr: "GITSTACK_STORAGE_DELETE_AGE is not a duration"},
		{name: "a short delete age with dev auth", raw: core(envRuntime{StorageDeleteAge: "1s", DevAuth: true}),
			want: with(func(c *StorageConfig) { c.DeleteAge, c.ShortDeleteAge = time.Second, true })},
		{name: "stall that does not parse", raw: core(envRuntime{StorageStallAfterUpload: "x", DevAuth: true}), configErr: "GITSTACK_STORAGE_STALL_AFTER_UPLOAD is not a duration"},
		{name: "deletes on", raw: core(envRuntime{StorageDeletes: "on"}), want: with(func(c *StorageConfig) { c.Deletes = true })},
		{name: "deletes typo", raw: core(envRuntime{StorageDeletes: "yes"}), configErr: "GITSTACK_STORAGE_DELETES is not on"},
		{name: "deletes on with a delete age in doubt", raw: core(envRuntime{StorageDeletes: "on", StorageDeleteAge: "1h"}), configErr: "GITSTACK_STORAGE_DELETE_AGE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := storageFromEnv(tc.raw)
			if tc.configErr != "" {
				if !strings.Contains(got.ConfigError, tc.configErr) {
					t.Fatalf("ConfigError = %q; want %q", got.ConfigError, tc.configErr)
				}
				if got.Deletes || got.DatabaseURL != "" {
					t.Fatalf("a config error left settings in use: %+v", got)
				}
				r := tc.raw
				for _, v := range []string{r.StorageDatabaseURL, r.StorageObjStore, r.StorageDeleteAge, r.StorageStallAfterUpload, r.StorageDeletes} {
					if v != "" && strings.Contains(got.ConfigError, v) {
						t.Fatalf("ConfigError %q carries the value %q", got.ConfigError, v)
					}
				}
				return
			}
			if tc.warning != "" && !strings.Contains(got.Warning, tc.warning) {
				t.Fatalf("Warning = %q; want %q", got.Warning, tc.warning)
			}
			if tc.warning == "" && got.Warning != "" {
				t.Fatalf("unexpected Warning %q", got.Warning)
			}
			got.Warning = ""
			if got != tc.want {
				t.Fatalf("got %+v; want %+v", got, tc.want)
			}
		})
	}
}

// Through the whole environment parse, no storage setting stops the parse
// itself: a setting the core cannot use is the storage's ConfigError,
// which the storage node turns into the server's refusal to start (and
// check-config into a failure).
func TestStorageMistakesAreTheCoresConfigError(t *testing.T) {
	base := map[string]string{
		"GITSTACK_SECRET_KEY":   "k",
		"GITSTACK_DATABASE_URL": "postgres://u:pw@db/x",
		"GITSTACK_OBJSTORE":     "s3://b/p/",
		// Set empty, so nothing from the outer environment leaks in.
		"GITSTACK_STORAGE_DELETES": "", "GITSTACK_STORAGE_DELETE_AGE": "",
		"GITSTACK_STORAGE_STALL_AFTER_UPLOAD": "", "GITSTACK_STORAGE_SCRATCH": t.TempDir(),
	}
	for _, tc := range []struct {
		name      string
		env       map[string]string
		configErr string
	}{
		{name: "the core's settings", env: map[string]string{}},
		{name: "a bad delete age", env: map[string]string{"GITSTACK_STORAGE_DELETES": "on", "GITSTACK_STORAGE_DELETE_AGE": "forever"},
			configErr: "GITSTACK_STORAGE_DELETE_AGE"},
		{name: "a bad stall", env: map[string]string{"GITSTACK_STORAGE_STALL_AFTER_UPLOAD": "x"},
			configErr: "GITSTACK_STORAGE_STALL_AFTER_UPLOAD"},
		{name: "a missing bucket", env: map[string]string{"GITSTACK_OBJSTORE": ""}, configErr: "GITSTACK_OBJSTORE is not set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearRuntimeEnv(t)
			for k, v := range base {
				t.Setenv(k, v)
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			raw, err := readEnvRuntime()
			if err != nil {
				t.Fatalf("the environment did not parse: %v", err)
			}
			rt, err := runtimeFromEnv(raw, "")
			if err != nil {
				t.Fatalf("the environment did not parse: %v", err)
			}
			st := rt.Config.Storage
			if tc.configErr != "" && st.Deletes {
				t.Fatalf("deletes on with a setting in doubt: %+v", st)
			}
			if !strings.Contains(st.ConfigError, tc.configErr) || (tc.configErr == "") != (st.ConfigError == "") {
				t.Fatalf("ConfigError = %q; want %q", st.ConfigError, tc.configErr)
			}
			if strings.Contains(st.ConfigError+st.Warning, "pw@") {
				t.Fatalf("a message carries the database URL: %q %q", st.ConfigError, st.Warning)
			}
		})
	}
}

// GITSTACK_STORAGE_SCRATCH is resolved to an absolute path, and the
// server's folders are under it: the core's, with the repo root's name
// space, and the fake GitHub's. Unset, they are under the system's temp
// dir.
func TestStorageScratchResolved(t *testing.T) {
	raw := func(scratch string) envRuntime {
		return envRuntime{Port: "18080", SecretKey: "k", GitHubAppMode: "local",
			StorageDatabaseURL: "postgres://x", StorageObjStore: "file:///b", StorageScratch: scratch}
	}
	scratch := filepath.Join(t.TempDir(), "scratch")
	rt, err := runtimeFromEnv(raw(scratch), "")
	if err != nil || rt.Config.Storage.Scratch != scratch {
		t.Fatalf("scratch: %+v %v", rt, err)
	}
	if got, want := rt.Config.RepoRoot, filepath.Join(scratch, "core", "repos"); got != want {
		t.Fatalf("RepoRoot = %q, want %q", got, want)
	}
	if got, want := rt.Config.GitHubApp.LocalRepoRoot, filepath.Join(scratch, "github"); got != want {
		t.Fatalf("the fake GitHub's folder = %q, want %q", got, want)
	}
	t.Chdir(t.TempDir())
	rt, err = runtimeFromEnv(raw("rel/scratch"), "")
	if err != nil || !filepath.IsAbs(rt.Config.Storage.Scratch) || !strings.HasSuffix(rt.Config.Storage.Scratch, "rel/scratch") {
		t.Fatalf("relative scratch: %+v %v", rt, err)
	}
	// A storage setting in error keeps the folders where the scratch
	// setting puts them.
	bad := raw(scratch)
	bad.StorageObjStore = ""
	if rt, err := runtimeFromEnv(bad, ""); err != nil || rt.Config.Storage.ConfigError == "" ||
		rt.Config.Storage.CoreFolder() != filepath.Join(scratch, "core") {
		t.Fatalf("a storage setting in error: %+v %v", rt.Config.Storage, err)
	}
	def := StorageConfig{}
	if got, want := def.CoreFolder(), filepath.Join(os.TempDir(), "gitstack-storage", "core"); got != want {
		t.Fatalf("default core folder = %q, want %q", got, want)
	}
}

// The cache budget defaults to half the scratch disk and takes a size or
// a share; one the core cannot read is its ConfigError. The crash drill
// runs only with dev auth, and is otherwise ignored and named.
func TestStorageCoreFromEnv(t *testing.T) {
	core := envRuntime{StorageDatabaseURL: "postgres://x", StorageObjStore: "file:///b"}
	got := storageFromEnv(core)
	if got.ConfigError != "" || got.Warning != "" ||
		got.DatabaseURL != "postgres://x" || got.ObjStore != "file:///b" {
		t.Fatalf("core: %+v", got)
	}
	if got.CacheBudgetBytes != 0 || got.CacheBudgetPercent != DefaultCacheBudgetPercent || got.CacheBudget() != "50% of the scratch disk" {
		t.Fatalf("core's default cache budget: %+v", got)
	}
	for _, tc := range []struct {
		raw   string
		bytes int64
		pct   int
		name  string
	}{
		{"20GiB", 20 << 30, 0, "20 GiB"},
		{"1536 M", 1536 << 20, 0, "1536 MiB"},
		{"1000", 1000, 0, "1000 bytes"},
		{"40%", 0, 40, "40% of the scratch disk"},
		{" 90 % ", 0, 90, "90% of the scratch disk"},
	} {
		budget := core
		budget.StorageCacheBudget = tc.raw
		got := storageFromEnv(budget)
		if got.ConfigError != "" || got.CacheBudgetBytes != tc.bytes || got.CacheBudgetPercent != tc.pct || got.CacheBudget() != tc.name {
			t.Fatalf("GITSTACK_STORAGE_CACHE_BUDGET=%q: %+v (%s)", tc.raw, got, got.CacheBudget())
		}
	}
	for _, raw := range []string{"0", "0%", "91%", "-1", "lots", "50%%", "1.5GiB"} {
		budget := core
		budget.StorageCacheBudget = raw
		got := storageFromEnv(budget)
		if !strings.Contains(got.ConfigError, "GITSTACK_STORAGE_CACHE_BUDGET is not a size") ||
			(len(raw) > 3 && strings.Contains(got.ConfigError, raw)) {
			t.Fatalf("GITSTACK_STORAGE_CACHE_BUDGET=%q: %+v", raw, got)
		}
	}

	drill := core
	drill.StorageStallAfterUpload, drill.StorageStallAfterCommit, drill.DevAuth = "2s", "3s", true
	if got = storageFromEnv(drill); got.StallAfterUpload != 2*time.Second || got.StallAfterCommit != 3*time.Second || got.Warning != "" {
		t.Fatalf("the crash drill with dev auth: %+v", got)
	}
	drill.DevAuth = false
	got = storageFromEnv(drill)
	if got.ConfigError != "" || got.StallAfterUpload != 0 || got.StallAfterCommit != 0 ||
		!strings.Contains(got.Warning, "GITSTACK_STORAGE_STALL_AFTER_UPLOAD, GITSTACK_STORAGE_STALL_AFTER_COMMIT ignored: the crash drill needs GITSTACK_DEV_AUTH=true") {
		t.Fatalf("the crash drill without dev auth: %+v", got)
	}
}

// A share of the scratch disk warns on Railway, where the overlay's
// reported size can be the host's; a size, or settings the core cannot
// use, does not.
func TestRailwayCacheBudgetWarning(t *testing.T) {
	core := storageFromEnv(envRuntime{StorageDatabaseURL: "postgres://x", StorageObjStore: "file:///b"})
	if w := core.RailwayCacheBudgetWarning(); !strings.Contains(w, "50% of the scratch disk") || !strings.Contains(w, "set an explicit size") {
		t.Fatalf("default budget: %q", w)
	}
	sized := storageFromEnv(envRuntime{StorageDatabaseURL: "postgres://x", StorageObjStore: "file:///b", StorageCacheBudget: "20GiB"})
	if w := sized.RailwayCacheBudgetWarning(); w != "" {
		t.Fatalf("a sized budget warns: %q", w)
	}
	if w := storageFromEnv(envRuntime{}).RailwayCacheBudgetWarning(); w != "" {
		t.Fatalf("a core with no settings warns: %q", w)
	}
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if RunningOnRailway(getenv) {
		t.Fatal("no Railway variable reads as Railway")
	}
	env["RAILWAY_REPLICA_ID"] = "r1"
	if !RunningOnRailway(getenv) {
		t.Fatal("RAILWAY_REPLICA_ID does not read as Railway")
	}
}
