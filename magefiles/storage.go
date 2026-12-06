//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// The storage core, locally (docs/design/2026-10-17-cloud-storage.md,
// "Local first"; docs/design/2026-11-15-no-volume.md). The core is the
// server's only storage: every sandbox server runs it over a database of
// its own on gitstack-pg and a prefix of its own in a bucket on
// gitstack-minio, both named by the sandbox's port, so worktrees never
// share a copy. `mage storage e2e` is its scripted end-to-end run.

const (
	// sandboxBucket holds every sandbox's storage, one prefix each.
	sandboxBucket = "gitstack-sandbox"
	// storageEnvMarker heads the storage lines in sandbox.env.
	storageEnvMarker = "# storage core (Postgres and the bucket; every sandbox)"
)

// storageEnvKeys are the sandbox.env lines the storage block owns. Its
// database URL is not one of them: every sandbox has it, in the review
// data lines (reviewdata.go), and the storage uses the same database.
var storageEnvKeys = []string{
	"GITSTACK_OBJSTORE", "GITSTACK_STORAGE_SCRATCH", "GITSTACK_STORAGE_DELETES",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_REGION", "AWS_ENDPOINT_URL_S3",
}

func sandboxStorageDB(p Profile) string { return fmt.Sprintf("gitstack_sandbox_%d", p.Port) }

func sandboxStoragePrefix(p Profile) string { return fmt.Sprintf("sandbox-%d/", p.Port) }

func sandboxStorageURL(p Profile) string {
	return strings.Replace(dbURL, "/gitstack?", "/"+sandboxStorageDB(p)+"?", 1)
}

// sandboxStorageEnv is the sandbox.env lines of the storage core.
func sandboxStorageEnv(p Profile) [][2]string {
	return [][2]string{
		{"GITSTACK_OBJSTORE", "s3://" + sandboxBucket + "/" + sandboxStoragePrefix(p)},
		// Inside dev/sandbox, so
		// `mage sandbox destroy` removes it. It holds the repo caches.
		{"GITSTACK_STORAGE_SCRATCH", filepath.Join(p.ServerDir, "storage-scratch")},
		// The sandbox's own bucket prefix and database: its deleting jobs
		// delete for real (they are off unless a deployment turns them on).
		{"GITSTACK_STORAGE_DELETES", "on"},
		{"AWS_ACCESS_KEY_ID", minioUser},
		{"AWS_SECRET_ACCESS_KEY", minioPassword},
		{"AWS_REGION", "us-east-1"},
		{"AWS_ENDPOINT_URL_S3", minioURL},
	}
}

// folderStorageEnv is the storage core's settings over a folder store in
// dir, a self-host's shape: the server links a new folder store to its
// database itself at its first start, so it needs no gsadmin storage
// bind. The first-boot sandbox and the dev environment run on it.
func folderStorageEnv(dir string) [][2]string {
	return [][2]string{
		{"GITSTACK_OBJSTORE", "file://" + filepath.Join(dir, "storage-objects")},
		{"GITSTACK_STORAGE_SCRATCH", filepath.Join(dir, "storage-scratch")},
	}
}

// sandboxFlags are the options of `mage sandbox up` and `reload`.
type sandboxFlags struct {
	// localhost is --localhost / --no-localhost: serve the sandbox at
	// localhost instead of 127.0.0.1 (passkeys need a domain). +1 turns
	// it on, -1 off, 0 keeps it.
	localhost int
}

// parseSandboxFlags reads a sandbox subcommand's operands.
func parseSandboxFlags(rest []string) (sandboxFlags, error) {
	var f sandboxFlags
	for _, a := range rest {
		switch a {
		case "--localhost":
			f.localhost = 1
		case "--no-localhost":
			f.localhost = -1
		default:
			return sandboxFlags{}, errors.Errorf("unknown option %q (want --localhost or --no-localhost)", a)
		}
	}
	return f, nil
}

// wantHost is the host the flags ask for, given the one the sandbox has
// now ("" before its first up).
func (f sandboxFlags) wantHost(current string) string {
	switch {
	case f.localhost > 0:
		return sandboxHostName
	case f.localhost < 0:
		return sandboxHostIP
	case current == "":
		return sandboxHostIP
	}
	return current
}

// sandboxStorageLinesCurrent reports whether sandbox.env's storage lines
// are the ones sandboxStorageEnv writes: other lines are rewritten.
func sandboxStorageLinesCurrent(p Profile) bool {
	for _, kv := range sandboxStorageEnv(p) {
		if v, err := readEnvValue(p.EnvFile, kv[0]); err != nil || v != kv[1] {
			return false
		}
	}
	return true
}

// applySandboxStorage writes sandbox.env's storage lines unless they are
// current, and makes sure the sandbox's database and bucket exist. Run
// before the server starts.
func applySandboxStorage(ctx context.Context, p Profile) error {
	if err := writeSandboxStorageLines(p); err != nil {
		return err
	}
	if err := dbUp(ctx); err != nil {
		return err
	}
	if err := minioUp(ctx); err != nil {
		return err
	}
	if err := ensureSandboxDB(ctx, p); err != nil {
		return err
	}
	return ensureSandboxBucket(ctx)
}

// writeSandboxStorageLines writes sandbox.env's storage lines unless they
// are current.
func writeSandboxStorageLines(p Profile) error {
	if sandboxStorageLinesCurrent(p) {
		return nil
	}
	_, err := readEnvValue(p.EnvFile, "GITSTACK_OBJSTORE")
	had := err == nil
	if err := setEnvLines(p.EnvFile, sandboxStorageEnv(p)); err != nil {
		return err
	}
	if had {
		fmt.Println("sandbox: storage lines rewritten")
	} else {
		fmt.Printf("sandbox: storage core on database %s on %s, s3://%s/%s on %s\n",
			sandboxStorageDB(p), dbContainer, sandboxBucket, sandboxStoragePrefix(p), minioContainer)
	}
	return nil
}

// setEnvLines rewrites the env file without any storage line, then
// appends lines under the storage marker.
func setEnvLines(path string, lines [][2]string) error {
	return setEnvBlock(path, storageEnvMarker, storageEnvKeys, lines)
}

// setEnvBlock rewrites the block of sandbox.env that marker heads: every
// line setting one of keys goes, wherever it is, and lines (none removes
// the block) are appended under marker.
func setEnvBlock(path, marker string, keys []string, lines [][2]string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return errors.Wrap(err, "read sandbox env")
	}
	drop := map[string]bool{}
	for _, k := range keys {
		drop[k] = true
	}
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		k, _, _ := strings.Cut(strings.TrimSpace(l), "=")
		if drop[strings.TrimSpace(k)] || l == marker {
			continue
		}
		out = append(out, l)
	}
	if len(lines) > 0 {
		out = append(out, marker)
		for _, kv := range lines {
			out = append(out, fmt.Sprintf("%s=%q", kv[0], kv[1]))
		}
	}
	return os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o600)
}

// ensureSandboxDB creates the sandbox's database on gitstack-pg; the
// server makes its tables. It records the env file that owns the database
// in the database's comment, so `mage sandbox gc` can tell a live
// sandbox's database from an orphan's, even one from another clone.
func ensureSandboxDB(ctx context.Context, p Profile) error {
	if err := ensureDatabase(ctx, sandboxStorageDB(p)); err != nil {
		return err
	}
	comment := "'" + strings.ReplaceAll(sandboxOwnerComment(p.EnvFile), "'", "''") + "'"
	return docker(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-qc",
		"COMMENT ON DATABASE "+sandboxStorageDB(p)+" IS "+comment)
}

// ensureDatabase creates the database name on gitstack-pg unless it is
// there.
func ensureDatabase(ctx context.Context, name string) error {
	out, err := dockerOutput(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-tAc",
		"SELECT 1 FROM pg_database WHERE datname = '"+name+"'")
	if err != nil {
		return err
	}
	if out == "1" {
		return nil
	}
	return docker(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-qc", "CREATE DATABASE "+name)
}

// mc runs MinIO's client inside gitstack-minio against the server there.
func mc(ctx context.Context, args ...string) (string, error) {
	return dockerOutput(ctx, append([]string{"exec", "--env",
		fmt.Sprintf("MC_HOST_local=http://%s:%s@127.0.0.1:9000", minioUser, minioPassword),
		minioContainer, "mc", "--config-dir", "/tmp/mc"}, args...)...)
}

func ensureSandboxBucket(ctx context.Context) error {
	_, err := mc(ctx, "mb", "--ignore-existing", "local/"+sandboxBucket)
	return err
}

// dropSandboxStorage removes the sandbox's database (its app tables,
// review data and the storage's tables) and bucket prefix: part of `mage
// sandbox destroy` and `reset`. The containers stay. A prefix left
// behind would hold a marker the next sandbox on this port refuses to
// bind.
func dropSandboxStorage(ctx context.Context, p Profile) error {
	if p.Port == 0 {
		return nil
	}
	if state, _ := dbContainerState(ctx); state == "running" {
		if err := docker(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-qc",
			"DROP DATABASE IF EXISTS "+sandboxStorageDB(p)+" WITH (FORCE)"); err != nil {
			return err
		}
	}
	// The tests start MinIO too, so it can run without the sandbox's bucket.
	if state, _ := containerState(ctx, minioContainer); state == "running" {
		if _, err := mc(ctx, "stat", "local/"+sandboxBucket); err == nil {
			if _, err := mc(ctx, "rm", "--recursive", "--force", "local/"+sandboxBucket+"/"+sandboxStoragePrefix(p)); err != nil {
				return err
			}
		}
	}
	fmt.Printf("sandbox: removed storage database %s and s3://%s/%s\n", sandboxStorageDB(p), sandboxBucket, sandboxStoragePrefix(p))
	return nil
}

// writeSandboxGsadmin writes dev/sandbox/gsadmin, gsadmin pointed at this
// sandbox as a site admin (user ops), with the storage's settings for
// `gsadmin storage rebuild`. It builds gsadmin into the shared bin folder.
func writeSandboxGsadmin(ctx context.Context, root string, p Profile) error {
	if err := cmd.Run(ctx, cmd.WithDir(root),
		cmd.WithCMD("go", "build", "-o", filepath.Join(p.BinDir, "gsadmin"), "./cmd/gsadmin")); err != nil {
		return errors.Wrap(err, "go build gsadmin")
	}
	tokFile := filepath.Join(p.ServerDir, "gsadmin.token")
	tok, err := os.ReadFile(tokFile)
	if err != nil {
		out, err := cmd.Output(ctx,
			cmd.WithCMD(filepath.Join(p.BinDir, "gitstack-server"),
				"dev", "mint-device-token", "--handle", "ops", "--name", "ops-gsadmin", "--admin"),
			cmd.WithEnv("GITSTACK_ENV_FILE="+p.EnvFile))
		if err != nil {
			return errors.Wrap(err, "mint the sandbox's gsadmin token")
		}
		tok = []byte(strings.TrimSpace(string(out)))
		if err := os.WriteFile(tokFile, tok, 0o600); err != nil {
			return err
		}
	}
	caFile, err := sandboxCAFile(ctx, p)
	if err != nil {
		return err
	}
	cfg := fmt.Sprintf("default_env = \"sandbox\"\n\n[env.sandbox]\nserver = %q\ntoken = %q\n", p.BaseURL(), trim(tok))
	if caFile != "" {
		cfg += fmt.Sprintf("ca_file = %q\n", caFile)
	}
	cfgFile := filepath.Join(p.ServerDir, "gsadmin.toml")
	if err := os.WriteFile(cfgFile, []byte(cfg), 0o600); err != nil {
		return err
	}
	var env strings.Builder
	for _, kv := range append(sandboxStorageEnv(p), [2]string{"GITSTACK_DATABASE_URL", sandboxStorageURL(p)}) {
		fmt.Fprintf(&env, " %s=%q", kv[0], kv[1])
	}
	script := fmt.Sprintf(`#!/usr/bin/env bash
# Generated by `+"`mage sandbox up`"+`. gsadmin as this sandbox's site admin, with
# the storage settings `+"`gsadmin storage rebuild`"+` reads.
exec env GSADMIN_CONFIG=%q%s %q "$@"
`, cfgFile, env.String(), filepath.Join(p.BinDir, "gsadmin"))
	return os.WriteFile(filepath.Join(p.Root, "gsadmin"), []byte(script), 0o755)
}

// storageTarget dispatches `mage storage <sub>`.
func storageTarget(ctx context.Context) error {
	sub, rest := GetConfig(ctx).sub()
	switch sub {
	case "", "-h", "--help", "help":
		return helpFor("storage")
	case "e2e":
		return storageE2E(ctx, rest)
	case "psql":
		return storagePsql(ctx, rest)
	case "bucket":
		return storageBucket(ctx, rest)
	case "s3test":
		return storageS3Test(ctx, rest)
	default:
		return unknownSub("storage", sub)
	}
}

// storageE2E runs TestStorageCoreE2E
// (test/integration/storage_core_e2e_test.go), the storage core's
// end-to-end run: a server set up like the sandbox's, over a database of
// its own on gitstack-pg and a MinIO container of its own (it stops that
// one for the outage, never gitstack-minio), driven through every kind
// of write and checked against the truth, with a wiped cache, crashes
// mid-push and mid-land, a bucket outage, conflicting pushes and two
// servers sharing the truth. It cleans up after itself; extra args go to
// go test. --core, which once picked this run over the shadow's, is
// accepted and changes nothing.
func storageE2E(ctx context.Context, rest []string) error {
	if len(rest) > 0 && rest[0] == "--core" {
		rest = rest[1:]
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	if err := dbUp(ctx); err != nil {
		return err
	}
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	env = append(env, "STORAGE_E2E_MINIO_IMAGE="+minioImage)
	// The integration suite points HOME at a scratch folder, which hides
	// docker's config (and Colima's context) from the docker the test runs.
	if os.Getenv("DOCKER_CONFIG") == "" {
		if home, err := os.UserHomeDir(); err == nil {
			env = append(env, "DOCKER_CONFIG="+filepath.Join(home, ".docker"))
		}
	}
	args := append([]string{"test", "-tags", "integration,storagee2e", "-count=1", "-v", "-timeout", "30m",
		"-run", "^TestStorageCoreE2E$", "./test/integration/"}, rest...)
	return cmd.Run(ctx, cmd.WithDir(root), cmd.WithEnv(env...), cmd.WithCMD("go", args...))
}

// finishSandboxStorage runs once the server is up: it writes the gsadmin
// wrapper, then links the sandbox's bucket prefix to its database
// through `gsadmin storage bind`, the command an operator runs once per
// environment, so the sandbox's deleting jobs run with no setup (a bind
// of a pair already linked changes nothing).
func finishSandboxStorage(ctx context.Context, root string, p Profile) error {
	if err := writeSandboxGsadmin(ctx, root, p); err != nil {
		return err
	}
	if err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD(filepath.Join(p.Root, "gsadmin"), "storage", "bind")); err != nil {
		return errors.Wrap(err, "link the sandbox's bucket to its database (gsadmin storage bind)")
	}
	return nil
}
