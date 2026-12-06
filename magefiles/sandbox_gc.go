//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// `mage sandbox gc` removes what sandboxes that are gone left behind: a
// worktree removed without `mage sandbox destroy`, or an agent that died
// first, leaves its database and bucket prefix on the shared containers and
// its auth profiles and git credential helpers in the user's config, all
// named by its port.
//
// A port's sandbox is gone when no worktree of this clone has an env file
// naming the port, nothing listens on it, and no client is connected to its
// database. A sandbox database also records the env file that made it
// (sandboxOwnerComment), so one from another clone of the repo is kept while
// that file names its port. A database from before the record, with no
// worktree of this clone claiming it, is judged by this clone alone; a
// stopped sandbox in another clone needs one `up` or `reload` to record its
// owner before gc runs here.

// sandboxOwnerPrefix starts the comment on a sandbox's database that names
// the env file owning it.
const sandboxOwnerPrefix = "gitstack sandbox: "

func sandboxOwnerComment(envFile string) string { return sandboxOwnerPrefix + envFile }

var (
	sandboxDBName       = regexp.MustCompile(`^gitstack_sandbox_([0-9]+)$`)
	sandboxProfileEntry = regexp.MustCompile(`^sandbox-([0-9]+)-.+$`)
	sandboxPrefixEntry  = regexp.MustCompile(`^sandbox-([0-9]+)/$`)
	sandboxHelperKey    = regexp.MustCompile(`^credential\.https?://(?:127\.0\.0\.1|localhost):([0-9]+)\.helper$`)
)

// sandboxRemains is what one port's sandbox left on this machine.
type sandboxRemains struct {
	port      int
	db        string // its database on gitstack-pg, or ""
	dbOwner   string // the env file the database records, or ""
	dbClients int    // clients connected to the database
	prefix    bool   // its bucket prefix exists
	profiles  []string
	helpers   []string // git credential helper keys of gs's for its URLs
}

// sandboxGC lists every port's remains, judges each, and removes the ones
// whose sandbox is gone (only lists them with --dry-run).
func sandboxGC(ctx context.Context, root string, rest []string) error {
	dryRun := false
	for _, a := range rest {
		if a != "--dry-run" {
			return errors.Errorf("mage sandbox gc: unknown argument %q (the only one is --dry-run)", a)
		}
		dryRun = true
	}
	remains, notes, err := findSandboxRemains(ctx)
	if err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Println("sandbox gc:", n)
	}
	live, err := liveSandboxEnvFiles(ctx, root)
	if err != nil {
		return err
	}
	ports := make([]int, 0, len(remains))
	for port := range remains {
		ports = append(ports, port)
	}
	sort.Ints(ports)
	verb := "removed"
	if dryRun {
		verb = "would remove"
	}
	removed := 0
	for _, port := range ports {
		r := remains[port]
		gone, why := judgeSandboxRemains(*r, live, portIsFree)
		if !gone {
			fmt.Printf("sandbox gc: kept %d: %s\n", port, why)
			continue
		}
		if !dryRun {
			if err := removeSandboxRemains(ctx, *r); err != nil {
				fmt.Printf("sandbox gc: %d: %v; kept the rest\n", port, err)
				continue
			}
		}
		removed++
		fmt.Printf("sandbox gc: %s %d (%s): %s\n", verb, port, why, strings.Join(r.describe(), ", "))
	}
	if removed == 0 {
		fmt.Println("sandbox gc: nothing to remove")
	}
	return nil
}

// judgeSandboxRemains reports whether the sandbox that left r is gone,
// and why it is or is not. live maps the ports this clone's worktrees'
// env files name to those files; free reports whether nothing listens on
// a port.
func judgeSandboxRemains(r sandboxRemains, live map[int]string, free func(int) bool) (bool, string) {
	if env, ok := live[r.port]; ok {
		return false, "the sandbox of " + env
	}
	gone := "no worktree's env file names it"
	if r.dbOwner != "" {
		gone = r.dbOwner + " is gone"
		if port, ok := envFilePort(r.dbOwner); ok {
			if port == r.port {
				return false, "the sandbox of " + r.dbOwner + ", which its database records"
			}
			gone = fmt.Sprintf("%s names port %d now", r.dbOwner, port)
		}
	}
	if r.dbClients > 0 {
		return false, fmt.Sprintf("%d clients are connected to %s", r.dbClients, r.db)
	}
	if !free(r.port) {
		return false, fmt.Sprintf("something listens on 127.0.0.1:%d; if its worktree is gone, stop that server first (AGENTS.md, Agent rules)", r.port)
	}
	return true, gone
}

// describe lists r's remains for printing.
func (r sandboxRemains) describe() []string {
	var out []string
	if r.db != "" {
		out = append(out, "database "+r.db)
	}
	if r.prefix {
		out = append(out, fmt.Sprintf("s3://%s/sandbox-%d/", sandboxBucket, r.port))
	}
	if len(r.profiles) > 0 {
		out = append(out, "profiles "+strings.Join(r.profiles, " "))
	}
	if len(r.helpers) > 0 {
		out = append(out, "git credential helpers "+strings.Join(r.helpers, " "))
	}
	return out
}

// removeSandboxRemains removes r's remains, the database first: a drop
// refused because a client connected since stops the rest.
func removeSandboxRemains(ctx context.Context, r sandboxRemains) error {
	if r.db != "" {
		// No FORCE: a client still connected means something uses it.
		if err := docker(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-qc",
			"DROP DATABASE IF EXISTS "+r.db); err != nil {
			return err
		}
	}
	p := Profile{Port: r.port}
	if r.prefix {
		if _, err := mc(ctx, "rm", "--recursive", "--force", "local/"+sandboxBucket+"/"+sandboxStoragePrefix(p)); err != nil {
			return err
		}
	}
	if err := removeSandboxProfiles(p); err != nil {
		return err
	}
	return removeSandboxGitHelpers(p)
}

// liveSandboxEnvFiles maps the port each sandbox and first-boot env file of
// this clone's worktrees names to that file.
func liveSandboxEnvFiles(ctx context.Context, root string) (map[int]string, error) {
	out, err := cmd.Output(ctx, cmd.WithCMD("git", "-C", root, "worktree", "list", "--porcelain"))
	if err != nil {
		return nil, errors.Wrap(err, "git worktree list")
	}
	live := map[int]string{}
	for _, line := range strings.Split(string(out), "\n") {
		wt, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		sandbox, err := resolveProfile("sandbox", wt)
		if err != nil {
			return nil, err
		}
		for _, env := range []string{sandbox.EnvFile, firstBootProfile(wt).EnvFile} {
			if port, ok := envFilePort(env); ok {
				live[port] = env
			}
		}
	}
	return live, nil
}

// envFilePort is the port an env file's GITSTACK_LISTEN names, when the
// file exists and names one.
func envFilePort(path string) (int, bool) {
	listen, err := readEnvValue(path, "GITSTACK_LISTEN")
	if err != nil {
		return 0, false
	}
	port, err := portFromListen(listen)
	return port, err == nil && port != 0
}

// findSandboxRemains gathers every port's remains: databases (gitstack-pg
// must be up, since only it says which databases are in use), bucket
// prefixes (skipped, with a note, when MinIO is down), auth profiles, and
// gs's git credential helpers for ports with any of the others.
func findSandboxRemains(ctx context.Context) (map[int]*sandboxRemains, []string, error) {
	if err := dockerReachable(ctx); err != nil {
		return nil, nil, err
	}
	if state, err := dbContainerState(ctx); err != nil {
		return nil, nil, err
	} else if state != "running" {
		return nil, nil, errors.Errorf("sandbox gc reads which sandbox databases are in use from %s, which is not running: run `mage db up` first", dbContainer)
	}
	remains := map[int]*sandboxRemains{}
	at := func(port int) *sandboxRemains {
		if remains[port] == nil {
			remains[port] = &sandboxRemains{port: port}
		}
		return remains[port]
	}
	var notes []string

	out, err := dockerOutput(ctx, "exec", dbContainer, "psql", "-U", dbUser, "-d", dbUser, "-tA", "-F", "\t", "-c",
		`SELECT d.datname, coalesce(shobj_description(d.oid, 'pg_database'), ''),
			(SELECT count(*) FROM pg_stat_activity a WHERE a.datname = d.datname AND a.pid <> pg_backend_pid())
		FROM pg_database d WHERE d.datname LIKE 'gitstack\_sandbox\_%'`)
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		m := sandboxDBName.FindStringSubmatch(f[0])
		if m == nil {
			continue
		}
		port, _ := strconv.Atoi(m[1])
		r := at(port)
		r.db = f[0]
		if owner, ok := strings.CutPrefix(f[1], sandboxOwnerPrefix); ok {
			r.dbOwner = owner
		}
		r.dbClients, _ = strconv.Atoi(f[2])
	}

	if state, _ := containerState(ctx, minioContainer); state != "running" {
		notes = append(notes, minioContainer+" is not running, so bucket prefixes were not checked")
	} else if _, err := mc(ctx, "stat", "local/"+sandboxBucket); err == nil {
		out, err := mc(ctx, "ls", "local/"+sandboxBucket+"/")
		if err != nil {
			return nil, nil, err
		}
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			}
			if m := sandboxPrefixEntry.FindStringSubmatch(f[len(f)-1]); m != nil {
				port, _ := strconv.Atoi(m[1])
				at(port).prefix = true
			}
		}
	}

	if home, err := os.UserHomeDir(); err == nil {
		entries, err := os.ReadDir(filepath.Join(home, ".config", "gs", "profiles"))
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, errors.Wrap(err, "list gs profiles")
		}
		for _, e := range entries {
			if m := sandboxProfileEntry.FindStringSubmatch(e.Name()); m != nil && e.IsDir() {
				port, _ := strconv.Atoi(m[1])
				r := at(port)
				r.profiles = append(r.profiles, e.Name())
			}
		}
	}

	// Helpers alone never make a port a sandbox's: the dev env and other
	// local servers sign in through gs too.
	helpers, err := gsHelperKeys()
	if err != nil {
		return nil, nil, err
	}
	for _, key := range helpers {
		m := sandboxHelperKey.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		port, _ := strconv.Atoi(m[1])
		if r := remains[port]; r != nil {
			r.helpers = append(r.helpers, strings.TrimSuffix(strings.TrimPrefix(key, "credential."), ".helper"))
		}
	}
	return remains, notes, nil
}

// gsHelperKeys is the credential.<url>.helper keys in the global git
// config that hold gs's helper.
func gsHelperKeys() ([]string, error) {
	out, err := exec.Command("git", "config", "--global", "--get-regexp", `^credential\..*\.helper$`).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, nil // no such keys
		}
		return nil, errors.Wrap(err, "read the global git config's credential helpers")
	}
	var keys []string
	for _, line := range strings.Split(string(out), "\n") {
		key, value, _ := strings.Cut(line, " ")
		if strings.HasPrefix(value, "!") && strings.HasSuffix(value, gsHelperTail) && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}
