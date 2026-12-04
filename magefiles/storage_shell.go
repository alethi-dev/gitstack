//go:build mage

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// `mage storage psql [query]` and `mage storage bucket [mc args]`: the
// cloud storage's database and bucket with no setup block
// (docs/guides/cloud-storage/README.md, labs; docs/operations/
// storage.md, "Looking at the storage by hand").
//
// The sandbox (the default): the database and the bucket prefix are read
// from this worktree's dev/sandbox/server/sandbox.env, the lines `mage
// sandbox up` wrote, and both tools run inside the shared
// containers (psql in gitstack-pg, mc in gitstack-minio), so nothing needs
// installing.
//
// Production (`--env prod`): the database through the Railway CLI (`railway
// connect` for a shell, or its public URL for one query), and the bucket
// through a read-only key an operator holds locally, never the app's key.
// Both are named in prodStorageFile; until it exists, each prints exactly
// what is missing and how to set it up.
//
// Production is read only by construction. psql runs every transaction
// read only (PGOPTIONS default_transaction_read_only=on) unless --write is
// given, which prints a warning and asks for the environment's name typed
// back; mc runs only the subcommands that read (prodMcReads). The
// password reaches psql in PG* variables, never on its command line.

// prodStorageFile holds the production storage's operator settings, one
// KEY=VALUE per line. It is local and never committed.
func prodStorageFile() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "gitstack", "storage-prod.env")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gitstack", "storage-prod.env")
}

// The keys of prodStorageFile.
const (
	prodPGService   = "PG_SERVICE"      // the Railway Postgres service that holds the storage tables
	prodRailwayEnv  = "RAILWAY_ENV"     // the Railway environment (default production)
	prodRailwayProj = "RAILWAY_PROJECT" // optional: the Railway project id, when this checkout is not linked
	prodBucketURL   = "BUCKET_URL"      // the bucket, as GITSTACK_OBJSTORE names it: s3://<bucket>/<prefix>/
	prodS3Endpoint  = "S3_ENDPOINT"     // the bucket's https endpoint
	prodReadKeyID   = "READ_KEY_ID"     // a read-only key made for people; never the app's AWS_ACCESS_KEY_ID
	prodReadSecret  = "READ_KEY_SECRET" // its secret
)

// storageEnvFlag splits --env <name> (or --env=<name>) off rest.
func storageEnvFlag(rest []string) (env string, out []string, err error) {
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch {
		case a == "--env":
			if i+1 >= len(rest) {
				return "", nil, errors.New("--env needs a value (sandbox or prod)")
			}
			env = rest[i+1]
			i++
		case strings.HasPrefix(a, "--env="):
			env = strings.TrimPrefix(a, "--env=")
		default:
			out = append(out, a)
		}
	}
	switch env {
	case "", "sandbox":
		return "sandbox", out, nil
	case "prod", "production":
		return "prod", out, nil
	}
	return "", nil, errors.Errorf("unknown --env %q (want sandbox or prod)", env)
}

// sandboxStorageSettings reads the storage lines of this worktree's
// sandbox.env: the database name, the bucket and prefix.
func sandboxStorageSettings(ctx context.Context) (db, bucket, prefix string, err error) {
	root, err := repoRoot(ctx)
	if err != nil {
		return "", "", "", err
	}
	p, err := resolveProfile("sandbox", root)
	if err != nil {
		return "", "", "", err
	}
	if _, err := os.Stat(p.EnvFile); err != nil {
		return "", "", "", errors.New("no sandbox in this worktree: run `mage sandbox up` first")
	}
	dbURL, err := readEnvValue(p.EnvFile, "GITSTACK_DATABASE_URL")
	if err != nil {
		return "", "", "", errors.Wrap(err, "sandbox.env: GITSTACK_DATABASE_URL")
	}
	u, err := url.Parse(dbURL)
	if err != nil {
		return "", "", "", errors.Wrap(err, "sandbox.env: GITSTACK_DATABASE_URL")
	}
	obj, err := readEnvValue(p.EnvFile, "GITSTACK_OBJSTORE")
	if err != nil {
		return "", "", "", errors.Wrap(err, "sandbox.env: GITSTACK_OBJSTORE")
	}
	bucket, prefix, err = splitS3URL(obj)
	if err != nil {
		return "", "", "", errors.Wrap(err, "sandbox.env: GITSTACK_OBJSTORE")
	}
	return strings.TrimPrefix(u.Path, "/"), bucket, prefix, nil
}

// splitS3URL splits s3://bucket/prefix/ into the bucket and the prefix
// (with its trailing slash, or "").
func splitS3URL(s string) (bucket, prefix string, err error) {
	rest, ok := strings.CutPrefix(s, "s3://")
	if !ok {
		return "", "", errors.Errorf("%q is not an s3:// URL", s)
	}
	bucket, prefix, _ = strings.Cut(rest, "/")
	if bucket == "" {
		return "", "", errors.Errorf("%q names no bucket", s)
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return bucket, prefix, nil
}

// psqlArgs splits psql's flags (the leading arguments that start with
// "-", such as -tA) from the query, the rest joined.
func psqlArgs(args []string) (flags []string, query string) {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		i++
	}
	return args[:i], strings.Join(args[i:], " ")
}

// writeFlag splits --write off rest.
func writeFlag(rest []string) (bool, []string) {
	var out []string
	write := false
	for _, a := range rest {
		if a == "--write" {
			write = true
			continue
		}
		out = append(out, a)
	}
	return write, out
}

// storagePsql runs `mage storage psql [--env prod [--write]] [psql flags] [query]`.
func storagePsql(ctx context.Context, rest []string) error {
	env, args, err := storageEnvFlag(rest)
	if err != nil {
		return err
	}
	write, args := writeFlag(args)
	flags, query := psqlArgs(args)
	if env == "prod" {
		if write {
			if err := confirmWrite(os.Stdin, os.Stderr, "prod"); err != nil {
				return err
			}
		}
		return prodPsql(ctx, flags, query, write)
	}
	if write {
		return errors.New("--write is for --env prod; the sandbox's psql already writes")
	}
	db, _, _, err := sandboxStorageSettings(ctx)
	if err != nil {
		return err
	}
	if state, _ := dbContainerState(ctx); state != "running" {
		return errors.Errorf("%s is not running: run `mage db up`", dbContainer)
	}
	dargs := []string{"exec", "-i"}
	if query == "" && stdinIsTerminal() {
		dargs = append(dargs, "-t")
	}
	dargs = append(dargs, dbContainer, "psql", "-U", dbUser, "-d", db)
	dargs = append(dargs, flags...)
	if query != "" {
		dargs = append(dargs, "-c", query)
	}
	return cmd.Run(ctx, cmd.WithCMD("docker", dargs...))
}

// storageBucket runs `mage storage bucket [--env prod] [mc args]`: mc
// with every path argument read relative to the storage's prefix. No
// arguments lists the prefix.
func storageBucket(ctx context.Context, rest []string) error {
	env, args, err := storageEnvFlag(rest)
	if err != nil {
		return err
	}
	if env == "prod" {
		return prodBucket(ctx, args)
	}
	_, bucket, prefix, err := sandboxStorageSettings(ctx)
	if err != nil {
		return err
	}
	if state, _ := containerState(ctx, minioContainer); state != "running" {
		return errors.Errorf("%s is not running: run `mage minio up`", minioContainer)
	}
	margs := mcArgs("local/"+bucket+"/"+prefix, args)
	dargs := append([]string{"exec", "-i", "--env",
		fmt.Sprintf("MC_HOST_local=http://%s:%s@127.0.0.1:9000", minioUser, minioPassword),
		minioContainer, "mc", "--config-dir", "/tmp/mc"}, margs...)
	return cmd.Run(ctx, cmd.WithCMD("docker", dargs...))
}

// mcArgs makes mc's arguments: the first is mc's subcommand (default ls),
// and every argument after it that is not a flag is a path under base. A
// command with no path gets base itself.
func mcArgs(base string, args []string) []string {
	if len(args) == 0 {
		return []string{"ls", base}
	}
	out := []string{args[0]}
	paths := 0
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-") {
			out = append(out, a)
			continue
		}
		out = append(out, base+strings.TrimPrefix(a, "/"))
		paths++
	}
	if paths == 0 {
		out = append(out, base)
	}
	return out
}

// prodStorageSettings reads prodStorageFile and lists what it lacks. It
// refuses a file that anyone but its owner can read: it holds a secret.
func prodStorageSettings(need ...string) (map[string]string, []string, error) {
	return settingsFile(prodStorageFile(), need...)
}

// settingsFile reads a local KEY=VALUE settings file that holds a key, and
// refuses one that group or world can read. A missing file reads as empty;
// missing lists the needed keys it lacks.
func settingsFile(path string, need ...string) (map[string]string, []string, error) {
	vals := map[string]string{}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		return nil, nil, errors.Errorf("%s can be read by others (mode %s); it holds a key: run `chmod 600 %s`", path, fi.Mode().Perm(), path)
	}
	if f, err := os.Open(path); err == nil {
		defer f.Close()
		s := bufio.NewScanner(f)
		for s.Scan() {
			line := strings.TrimSpace(s.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if ok {
				vals[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
	}
	var missing []string
	for _, k := range need {
		if vals[k] == "" {
			missing = append(missing, k)
		}
	}
	return vals, missing, nil
}

// confirmWrite is --write's gate: a warning in red on out, then env's
// name typed back on in. Anything else refuses.
func confirmWrite(in io.Reader, out io.Writer, env string) error {
	fmt.Fprintf(out, "\x1b[31mWRITE ACCESS to the %s storage database: this psql can change and delete rows that decide which bucket files are deleted.\x1b[0m\n", env)
	fmt.Fprintf(out, "Type %q to go on: ", env)
	line, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(line) != env {
		return errors.New("not confirmed; psql was not started")
	}
	return nil
}

// readOnlyPGOptions makes every transaction of a psql session read only.
const readOnlyPGOptions = "-c default_transaction_read_only=on"

// psqlEnv is the environment of a prod psql: the connection in PG*
// variables (the password never on the command line) and, unless write,
// read-only transactions. dbURL "" leaves the connection to the caller
// (railway connect supplies it).
func psqlEnv(dbURL string, write bool) ([]string, error) {
	var env []string
	if !write {
		env = append(env, "PGOPTIONS="+readOnlyPGOptions)
	}
	if dbURL == "" {
		return env, nil
	}
	u, err := url.Parse(dbURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		return nil, errors.New("DATABASE_PUBLIC_URL is not a postgres:// URL")
	}
	pw, _ := u.User.Password()
	env = append(env, "PGHOST="+u.Hostname(), "PGUSER="+u.User.Username(), "PGPASSWORD="+pw,
		"PGDATABASE="+strings.TrimPrefix(u.Path, "/"))
	if port := u.Port(); port != "" {
		env = append(env, "PGPORT="+port)
	}
	if mode := u.Query().Get("sslmode"); mode != "" {
		env = append(env, "PGSSLMODE="+mode)
	}
	return env, nil
}

// prodSetupHelp is what to do before the production storage can be
// reached by hand: it says exactly what is missing.
func prodSetupHelp(what string, missing []string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "production storage is not set up for %s: %s %s missing from %s\n\n",
		what, strings.Join(missing, ", "), map[bool]string{true: "is", false: "are"}[len(missing) == 1], prodStorageFile())
	b.WriteString(`See docs/operations/storage.md, "Looking at the storage by hand".
Create that file with:

  # the Railway Postgres service that holds the storage tables
  PG_SERVICE=<service name, as railway service lists it>
  RAILWAY_ENV=production
  # RAILWAY_PROJECT=<project id>   only when this checkout is not railway-linked
  # the bucket, as the server's GITSTACK_OBJSTORE names it
  BUCKET_URL=s3://<bucket>/<prefix>/
  S3_ENDPOINT=https://<the provider's S3 endpoint>
  # a READ-ONLY key made for people, never the app's AWS_ACCESS_KEY_ID
  READ_KEY_ID=<key id>
  READ_KEY_SECRET=<secret>

and chmod 600 it. psql needs the railway CLI (logged in) and a local psql;
the bucket needs mc (brew install minio/stable/mc).`)
	return errors.New(b.String())
}

func railwayArgs(vals map[string]string, args ...string) []string {
	env := vals[prodRailwayEnv]
	if env == "" {
		env = "production"
	}
	args = append(args, "--environment", env)
	if p := vals[prodRailwayProj]; p != "" {
		args = append(args, "--project", p)
	}
	return args
}

// prodPsql opens psql on the production storage database through the
// Railway CLI, or runs one query against the service's public URL; read
// only unless write.
func prodPsql(ctx context.Context, flags []string, query string, write bool) error {
	vals, missing, err := prodStorageSettings(prodPGService)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return prodSetupHelp("psql", missing)
	}
	if _, err := exec.LookPath("railway"); err != nil {
		return errors.New("the railway CLI is not installed (brew install railway), then `railway login`")
	}
	svc := vals[prodPGService]
	if query == "" {
		// An interactive shell: railway connect runs the local psql with
		// the database's credentials, over its public proxy or SSH.
		env, _ := psqlEnv("", write)
		return cmd.Run(ctx, cmd.WithCMD("railway", railwayArgs(vals, "connect", svc)...), cmd.WithEnv(env...))
	}
	if _, err := exec.LookPath("psql"); err != nil {
		return errors.New("a one-query run needs psql on PATH (brew install libpq)")
	}
	out, err := cmd.Output(ctx, cmd.WithCMD("railway", railwayArgs(vals, "variable", "list", "--service", svc, "--json")...))
	if err != nil {
		return errors.Wrapf(err, "railway variable list --service %s", svc)
	}
	var vars map[string]string
	if err := json.Unmarshal(out, &vars); err != nil {
		return errors.Wrap(err, "read railway's variables")
	}
	dbURL := vars["DATABASE_PUBLIC_URL"]
	if dbURL == "" {
		return errors.Errorf("the Railway service %s has no DATABASE_PUBLIC_URL (no public proxy); use `mage storage psql --env prod` with no query, which tunnels over SSH", svc)
	}
	env, err := psqlEnv(dbURL, write)
	if err != nil {
		return err
	}
	return cmd.Run(ctx, cmd.WithCMD("psql", append(flags, "-c", query)...), cmd.WithEnv(env...))
}

// prodBucket runs mc against the production bucket with the read-only
// human key from prodStorageFile.
func prodBucket(ctx context.Context, args []string) error {
	if err := prodMcAllowed(args); err != nil {
		return err
	}
	vals, missing, err := prodStorageSettings(prodBucketURL, prodS3Endpoint, prodReadKeyID, prodReadSecret)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return prodSetupHelp("the bucket", missing)
	}
	if _, err := exec.LookPath("mc"); err != nil {
		return errors.New("the bucket needs mc on PATH (brew install minio/stable/mc)")
	}
	bucket, prefix, err := splitS3URL(vals[prodBucketURL])
	if err != nil {
		return errors.Wrap(err, prodBucketURL)
	}
	ep, err := url.Parse(vals[prodS3Endpoint])
	if err != nil || ep.Scheme != "https" || ep.Host == "" {
		return errors.Errorf("%s must be an https URL, got %q", prodS3Endpoint, vals[prodS3Endpoint])
	}
	host := fmt.Sprintf("https://%s:%s@%s", url.QueryEscape(vals[prodReadKeyID]), url.QueryEscape(vals[prodReadSecret]), ep.Host)
	cfg, err := os.MkdirTemp("", "gitstack-mc-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cfg)
	margs := append([]string{"--config-dir", cfg}, mcArgs("prod/"+bucket+"/"+prefix, args)...)
	return cmd.Run(ctx, cmd.WithCMD("mc", margs...), cmd.WithEnv("MC_HOST_prod="+host))
}

// prodMcReads are the mc subcommands --env prod runs: the ones that only
// read. The key is read only too, but the tool refuses before it asks.
var prodMcReads = []string{"ls", "cat", "stat", "find", "du", "tree"}

// prodMcAllowed refuses an mc subcommand that is not a read, and find's
// --exec, which runs any command (an `mc rm` among them) with the prod
// host in its environment.
func prodMcAllowed(args []string) error {
	if len(args) == 0 {
		return nil
	}
	if !slices.Contains(prodMcReads, args[0]) {
		return errors.Errorf("mage storage bucket --env prod runs only %s: %q could change the production bucket, which is never done from a laptop",
			strings.Join(prodMcReads, ", "), args[0])
	}
	for _, a := range args[1:] {
		if a == "--exec" || strings.HasPrefix(a, "--exec=") {
			return errors.Errorf("mage storage bucket --env prod refuses %s --exec: it runs any command against the production bucket", args[0])
		}
	}
	return nil
}

// stdinIsTerminal reports whether stdin is a terminal, for docker exec's
// -t.
func stdinIsTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
