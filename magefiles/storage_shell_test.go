//go:build mage

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMcArgs(t *testing.T) {
	base := "local/gitstack-sandbox/sandbox-123/"
	for _, tc := range []struct {
		in, want []string
	}{
		{nil, []string{"ls", base}},
		{[]string{"ls", "--recursive"}, []string{"ls", "--recursive", base}},
		{[]string{"ls", "--recursive", "repos/01J/packs/"}, []string{"ls", "--recursive", base + "repos/01J/packs/"}},
		{[]string{"cat", "/gitstack-binding"}, []string{"cat", base + "gitstack-binding"}},
		{[]string{"cp", "repos/a.pack", "backup/a.pack"}, []string{"cp", base + "repos/a.pack", base + "backup/a.pack"}},
	} {
		if got := mcArgs(base, tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("mcArgs(%v) = %v; want %v", tc.in, got, tc.want)
		}
	}
}

func TestSplitS3URL(t *testing.T) {
	b, p, err := splitS3URL("s3://gitstack-sandbox/sandbox-123/")
	if err != nil || b != "gitstack-sandbox" || p != "sandbox-123/" {
		t.Fatalf("got %q %q %v", b, p, err)
	}
	if b, p, err = splitS3URL("s3://bucket"); err != nil || b != "bucket" || p != "" {
		t.Fatalf("no prefix: %q %q %v", b, p, err)
	}
	if _, _, err := splitS3URL("file:///x"); err == nil {
		t.Fatal("file:// accepted")
	}
}

func TestPsqlArgs(t *testing.T) {
	flags, q := psqlArgs([]string{"-tA", "SELECT", "1"})
	if strings.Join(flags, " ") != "-tA" || q != "SELECT 1" {
		t.Fatalf("got %v %q", flags, q)
	}
	if flags, q := psqlArgs(nil); len(flags) != 0 || q != "" {
		t.Fatalf("empty: %v %q", flags, q)
	}
}

func TestStorageEnvFlag(t *testing.T) {
	env, rest, err := storageEnvFlag([]string{"--env", "prod", "SELECT", "1"})
	if err != nil || env != "prod" || strings.Join(rest, " ") != "SELECT 1" {
		t.Fatalf("got %q %v %v", env, rest, err)
	}
	if env, _, _ := storageEnvFlag([]string{"ls"}); env != "sandbox" {
		t.Fatalf("default env %q", env)
	}
	if _, _, err := storageEnvFlag([]string{"--env=staging"}); err == nil {
		t.Fatal("unknown env accepted")
	}
}

// Until the production storage is set up, each shortcut names what is
// missing and where it goes.
func TestProdStorageNotSetUp(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	err := prodPsql(t.Context(), nil, "", false)
	if err == nil || !strings.Contains(err.Error(), "PG_SERVICE is missing from") || !strings.Contains(err.Error(), "READ-ONLY key") {
		t.Fatalf("psql: %v", err)
	}
	err = prodBucket(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "BUCKET_URL, S3_ENDPOINT, READ_KEY_ID, READ_KEY_SECRET are missing") {
		t.Fatalf("bucket: %v", err)
	}
	f := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "gitstack", "storage-prod.env")
	if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("BUCKET_URL=s3://b/p/\nS3_ENDPOINT=http://insecure\nREAD_KEY_ID=k\nREAD_KEY_SECRET=s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, missing, err := prodStorageSettings(prodBucketURL, prodS3Endpoint, prodReadKeyID, prodReadSecret); err != nil || len(missing) != 0 {
		t.Fatalf("missing %v, %v", missing, err)
	}
	// A settings file others can read is refused, with the fix.
	if err := os.Chmod(f, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := prodStorageSettings(prodBucketURL); err == nil || !strings.Contains(err.Error(), "chmod 600 "+f) {
		t.Fatalf("a readable settings file: %v", err)
	}
}

// The prod bucket runs only mc's reads.
func TestProdMcAllowed(t *testing.T) {
	for _, ok := range [][]string{nil, {"ls"}, {"ls", "--recursive", "repos/"}, {"cat", "gitstack-binding"}, {"stat", "x"}, {"find", "."}, {"du"}, {"tree"}} {
		if err := prodMcAllowed(ok); err != nil {
			t.Errorf("%v refused: %v", ok, err)
		}
	}
	for _, bad := range [][]string{{"rm", "x"}, {"cp", "a", "b"}, {"mv", "a", "b"}, {"mirror", "a", "b"}, {"rb"}, {"--recursive"}} {
		err := prodMcAllowed(bad)
		if err == nil || !strings.Contains(err.Error(), "runs only ls, cat, stat, find, du, tree") {
			t.Errorf("%v allowed: %v", bad, err)
		}
	}
	for _, bad := range [][]string{{"find", ".", "--exec", "mc rm {}"}, {"find", ".", "--exec=mc rm {}"}} {
		if err := prodMcAllowed(bad); err == nil || !strings.Contains(err.Error(), "--exec") {
			t.Errorf("%v allowed: %v", bad, err)
		}
	}
	// It refuses before it reads any setting.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := prodBucket(t.Context(), []string{"rm", "--recursive", "--force", "repos/"}); err == nil || !strings.Contains(err.Error(), "runs only") {
		t.Fatalf("prodBucket rm: %v", err)
	}
}

// --write asks for the environment's name typed back, and nothing else
// passes.
func TestConfirmWrite(t *testing.T) {
	for _, in := range []string{"", "\n", "yes\n", "PROD\n", "production\n"} {
		var out strings.Builder
		if err := confirmWrite(strings.NewReader(in), &out, "prod"); err == nil {
			t.Errorf("%q confirmed a write", in)
		}
		if !strings.Contains(out.String(), "WRITE ACCESS to the prod storage database") {
			t.Errorf("no warning: %q", out.String())
		}
	}
	var out strings.Builder
	if err := confirmWrite(strings.NewReader("prod\n"), &out, "prod"); err != nil {
		t.Fatalf("typed prod: %v", err)
	}
	// Without --write the storage command gives storagePsql no way round
	// the gate: --write is the only thing that drops read-only mode.
	if w, rest := writeFlag([]string{"--write", "-tA", "SELECT 1"}); !w || strings.Join(rest, " ") != "-tA SELECT 1" {
		t.Fatalf("writeFlag: %v %v", w, rest)
	}
}

// A prod psql gets its connection in PG* variables, and read-only
// transactions unless --write.
func TestPsqlEnv(t *testing.T) {
	env, err := psqlEnv("postgres://u:s3cret@db.example:6543/railway?sslmode=require", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PGOPTIONS=" + readOnlyPGOptions, "PGHOST=db.example", "PGPORT=6543", "PGUSER=u", "PGPASSWORD=s3cret", "PGDATABASE=railway", "PGSSLMODE=require"} {
		if !slices.Contains(env, want) {
			t.Errorf("env lacks %s: %v", want, env)
		}
	}
	if env, _ := psqlEnv("", true); slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "PGOPTIONS=") }) {
		t.Errorf("--write kept read-only mode: %v", env)
	}
	if _, err := psqlEnv("mysql://x@y/z", false); err == nil {
		t.Error("a mysql:// URL accepted")
	}
}

// The read-only option is real: psql with prod's default environment
// cannot create a table. Runs against gitstack-pg (mage db up); skipped
// without it or without psql.
func TestReadOnlyPsqlRefusesWrites(t *testing.T) {
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("no psql")
	}
	env, err := psqlEnv(dbURL, false)
	if err != nil {
		t.Fatal(err)
	}
	probe := exec.Command("psql", "-tAc", "SELECT 1")
	probe.Env = append(os.Environ(), env...)
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("gitstack-pg is not reachable: %v %s", err, out)
	}
	c := exec.Command("psql", "-v", "ON_ERROR_STOP=1", "-c", "CREATE TABLE mage_read_only_probe (i int)")
	c.Env = append(os.Environ(), env...)
	out, err := c.CombinedOutput()
	if err == nil {
		drop := exec.Command("psql", "-c", "DROP TABLE mage_read_only_probe")
		drop.Env = append(os.Environ(), "PGPASSWORD=gitstack")
		_ = drop.Run()
		t.Fatalf("a read-only psql created a table: %s", out)
	}
	if !strings.Contains(string(out), "read-only transaction") {
		t.Fatalf("refused for another reason: %s", out)
	}
}
