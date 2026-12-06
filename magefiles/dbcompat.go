//go:build mage

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// `mage db compat` checks that this tree's migrations leave the build
// production runs working: the hosted service rolls back by deploying an
// older build over the newer schema (docs/operations/production.md,
// "Schema changes: expand, then contract"). It exports the older build's
// source, puts this tree's migrations in it in place of its own, and runs
// a set of that build's integration tests and its page handler tests:
// the old code's queries then run against the schema this tree's
// migrations make. The migrations are SQL that goose applies the same way
// in either build, so this is the schema a rollback meets. The tests
// cover users, repos, pushes, reviews, comments, LGTMs, checks, lands,
// issues, lanes, deletes and the pages; a query only a path outside them
// runs is not checked.

// compatMigrationDirs are the goose migration sets on the database, as
// internal/storage/schemaver's migrationSets lists them.
var compatMigrationDirs = []string{
	"internal/server/db/migrations",
	"internal/server/review/reviewdb/migrations",
	"internal/storage/refstore/migrations",
}

// compatTests are the integration tests `mage db compat` runs by default:
// the product's main paths, across the tables each touches. --run
// replaces the list.
var compatTests = []string{
	"TestGSCloneCheckoutCommitPushReviewSubmitFlow",
	"TestInitFirstReviewLands",
	"TestScenarioCodeReviewFlow",
	"TestSubmitDeepStackLandsBottomUp",
	"TestSubmitStackAllOrNothingOnMissingLGTM",
	"TestStackReadyLine",
	"TestStackReflectsLGTMAndThreadCounts",
	"TestReviewsListFilterByStatus",
	"TestAggregateCommentsCarryBodyHTML",
	"TestActivityRecordsPushLandAndApproval",
	"TestLandedCommitCarriesTheReviewedTipsChecks",
	"TestPushPrintsVerdictsAndWaits",
	"TestPlannerAsksTheBuilderAsTheReadyLineMoves",
	"TestPolicyStarRequiredChecksUnion",
	"TestWebhookBuilderEndToEnd",
	"TestIssueCommentEditDelete",
	"TestLaneContributionEndToEnd",
	"TestRepoRestoreReanchorsSeededRecreate",
	"TestAdminUserDeleteLifecycle",
}

// prodVersionURL answers with the version production runs, in its
// X-Gs-Server-Version header.
const prodVersionURL = "https://gitstack.sh/api/v1/"

// goMigrationRE is a goose migration written in Go.
var goMigrationRE = regexp.MustCompile(`goose\.NewGoMigration\(\s*(\d+)\s*,`)

// compatPages is the old build's package of page handler tests: they
// render the review page, the repo home, settings and the rest over a
// database its migrations made. Its characterization snapshots expect a
// built UI, which the exported tree does not have, so they are skipped.
const (
	compatPages     = "./ui/server/"
	compatPagesSkip = "^TestCharacterize"
)

// dbCompat runs `mage db compat [<sha>] [--run <regex>] [--no-pages] [--keep]`.
func dbCompat(ctx context.Context, args []string) error {
	var sha, run string
	keep, pages := false, true
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--keep":
			keep = true
		case a == "--no-pages":
			pages = false
		case a == "--run":
			if i+1 >= len(args) {
				return errors.New("mage db compat: --run needs a test regex")
			}
			i++
			run = args[i]
		case strings.HasPrefix(a, "--run="):
			run = strings.TrimPrefix(a, "--run=")
		case strings.HasPrefix(a, "-"):
			return errors.Errorf("mage db compat: unknown flag %q (flags: --run <regex>, --no-pages, --keep)", a)
		case sha == "":
			sha = a
		default:
			return errors.Errorf("mage db compat: one commit only, got %q and %q", sha, a)
		}
	}
	if run == "" {
		run = "^(" + strings.Join(compatTests, "|") + ")$"
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	if sha == "" {
		if sha, err = prodSHA(ctx); err != nil {
			return errors.Wrap(err, "find the commit production runs (pass one: mage db compat <sha>)")
		}
		fmt.Printf("db compat: production runs %s\n", sha)
	}
	out, err := cmd.Output(ctx, cmd.WithDir(root), cmd.WithSilent(),
		cmd.WithCMD("git", "rev-parse", "--verify", "--quiet", sha+"^{commit}"))
	if err != nil {
		return errors.Errorf("mage db compat: %s is not a commit in this clone (gs fetch, then try again)", sha)
	}
	full := strings.TrimSpace(string(out))

	tree := filepath.Join(root, "dev", "compat", "tree")
	if err := exportTree(ctx, root, full, tree); err != nil {
		return err
	}
	if !keep {
		defer os.RemoveAll(tree)
	}
	if err := checkGoMigrations(root, tree); err != nil {
		return err
	}
	added, kept, err := overlayMigrations(root, tree)
	if err != nil {
		return err
	}
	if len(added) == 0 {
		fmt.Printf("db compat: %s already has every migration of this tree; running its tests over the same schema\n", full[:12])
	} else {
		fmt.Printf("db compat: running %s's tests over these migrations it does not have:\n", full[:12])
		for _, f := range added {
			fmt.Println("  " + f)
		}
	}
	if len(kept) > 0 {
		fmt.Printf("db compat: this tree is behind %s; keeping its migrations this tree lacks:\n", full[:12])
		for _, f := range kept {
			fmt.Println("  " + f)
		}
	}

	release, err := acquireTestSlot(ctx, root, "mage db compat")
	if err != nil {
		return err
	}
	defer release()
	env, cleanup, err := testEnv()
	if err != nil {
		return err
	}
	defer cleanup()
	names, err := integrationTests(tree, run)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return errors.Errorf("mage db compat: no integration test of %s matches %q", full[:12], run)
	}
	fmt.Printf("db compat: %d integration tests: %s\n", len(names), strings.Join(names, " "))
	procs, err := testProcs()
	if err != nil {
		return err
	}
	timeout, err := testTimeoutArgs(integrationTestTimeout, nil)
	if err != nil {
		return err
	}
	goArgs := append([]string{"test", "-count=1", "-tags", "integration", "-parallel", strconv.Itoa(procs)}, timeout...)
	goArgs = append(goArgs, "./test/integration/")
	broken := errors.Errorf("mage db compat: %s fails over this tree's schema, so rolling production back to it after these migrations would break it: stop using what the migration removes in a review that deploys first (expand, then contract)", full[:12])
	if err := goTestRetryingFailed(ctx, tree, env, goArgs, run); err != nil {
		return broken
	}
	if pages {
		fmt.Printf("db compat: the old build's page tests (%s)\n", compatPages)
		unitTimeout, err := testTimeoutArgs(unitTestTimeout, nil)
		if err != nil {
			return err
		}
		goArgs := append([]string{"test", "-count=1", "-parallel", strconv.Itoa(procs)}, unitTimeout...)
		goArgs = append(goArgs, "-skip", compatPagesSkip, compatPages)
		if err := goTestRetryingFailed(ctx, tree, env, goArgs, ""); err != nil {
			return broken
		}
	}
	fmt.Printf("db compat: %s passes over this tree's schema\n", full[:12])
	return nil
}

// failedTestRE is a top-level test go test reports failed.
var failedTestRE = regexp.MustCompile(`(?m)^--- FAIL: (Test\w+)`)

// goTestRetryingFailed runs go test with args (and -run run, when set) in
// dir, and runs the tests that failed once more: a test the schema breaks
// fails again, while one that failed because a loaded machine slowed it
// passes. A failure that names no test (a build error, the suite's setup)
// is returned as it is.
func goTestRetryingFailed(ctx context.Context, dir string, env, args []string, run string) error {
	first := args
	if run != "" {
		first = append(append([]string{}, args...), "-run", run)
	}
	var out bytes.Buffer
	c := cmd.CMD(ctx, cmd.WithDir(dir), cmd.WithEnv(env...), cmd.WithCMD("go", first...))
	c.Stdout = io.MultiWriter(os.Stdout, &out)
	err := c.Run()
	if err == nil {
		return nil
	}
	var failed []string
	for _, m := range failedTestRE.FindAllStringSubmatch(out.String(), -1) {
		failed = append(failed, m[1])
	}
	if len(failed) == 0 {
		return err
	}
	fmt.Printf("db compat: running the %d failed tests once more: %s\n", len(failed), strings.Join(failed, " "))
	again := append(append([]string{}, args...), "-run", "^("+strings.Join(failed, "|")+")$")
	if err := cmd.Run(ctx, cmd.WithDir(dir), cmd.WithEnv(env...), cmd.WithCMD("go", again...)); err != nil {
		return err
	}
	fmt.Printf("db compat: warning: %s failed once and then passed: flaky, not the schema\n", strings.Join(failed, " "))
	return nil
}

// testFuncRE is a top-level test in a Go test file.
var testFuncRE = regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)

// integrationTests are the old build's integration tests that run
// matches, read from their source: go test -list would boot the suite's
// server first. Catching a run that matches none matters, since go test
// passes it without running anything.
func integrationTests(tree, run string) ([]string, error) {
	re, err := regexp.Compile(run)
	if err != nil {
		return nil, errors.Wrapf(err, "mage db compat: --run %q", run)
	}
	files, err := filepath.Glob(filepath.Join(tree, "test", "integration", "*_test.go"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, m := range testFuncRE.FindAllSubmatch(b, -1) {
			if name := string(m[1]); name != "TestMain" && re.MatchString(name) {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

// prodSHA is the short commit production runs, from the build metadata of
// its version (0.22.0+2026.12.06.bfcf6e9).
func prodSHA(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, prodVersionURL, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	return shaFromVersion(res.Header.Get("X-Gs-Server-Version"))
}

var shortSHARE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// shaFromVersion is the commit in a server version's build metadata.
func shaFromVersion(v string) (string, error) {
	_, build, ok := strings.Cut(v, "+")
	if !ok {
		return "", errors.Errorf("server version %q has no build metadata", v)
	}
	sha := build[strings.LastIndex(build, ".")+1:]
	if !shortSHARE.MatchString(sha) {
		return "", errors.Errorf("server version %q ends in no commit", v)
	}
	return sha, nil
}

// exportTree writes commit's files to dir, emptied first, with git
// archive: the checkout and its git metadata stay as they are.
func exportTree(ctx context.Context, root, commit, dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tarball := dir + ".tar"
	defer os.Remove(tarball)
	if err := cmd.Run(ctx, cmd.WithDir(root), cmd.WithCMD("git", "archive", "--format=tar", "-o", tarball, commit)); err != nil {
		return errors.Wrap(err, "git archive")
	}
	return cmd.Run(ctx, cmd.WithCMD("tar", "-xf", tarball, "-C", dir))
}

// overlayMigrations writes this tree's migration files into the old
// tree's sets, and returns the ones the old tree did not have (added) and
// the old tree's that this tree does not have (kept: this tree is behind
// the old build, and a land would replay it onto them). Two files of a set
// sharing a version refuse the check, as goose would refuse the set.
func overlayMigrations(root, tree string) (added, kept []string, err error) {
	for _, dir := range compatMigrationDirs {
		oldDir, newDir := filepath.Join(tree, dir), filepath.Join(root, dir)
		if _, err := os.Stat(oldDir); err != nil {
			return nil, nil, errors.Errorf("mage db compat: the old build has no %s; it predates this check", dir)
		}
		old, err := filepath.Glob(filepath.Join(oldDir, "*.sql"))
		if err != nil {
			return nil, nil, err
		}
		files, err := filepath.Glob(filepath.Join(newDir, "*.sql"))
		if err != nil {
			return nil, nil, err
		}
		had, have := map[string]bool{}, map[string]bool{}
		for _, f := range old {
			had[filepath.Base(f)] = true
		}
		for _, f := range files {
			name := filepath.Base(f)
			have[name] = true
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, nil, err
			}
			if err := os.WriteFile(filepath.Join(oldDir, name), b, 0o644); err != nil {
				return nil, nil, err
			}
			if !had[name] {
				added = append(added, filepath.Join(dir, name))
			}
		}
		versions := map[string]string{}
		for name := range had {
			if !have[name] {
				kept = append(kept, filepath.Join(dir, name))
			}
		}
		all, err := filepath.Glob(filepath.Join(oldDir, "*.sql"))
		if err != nil {
			return nil, nil, err
		}
		for _, f := range all {
			name := filepath.Base(f)
			v, _, _ := strings.Cut(name, "_")
			v = strings.TrimLeft(v, "0")
			if other, ok := versions[v]; ok {
				return nil, nil, errors.Errorf("mage db compat: %s and %s in %s share a version: renumber this tree's after the old build's (gs sync first)", other, name, dir)
			}
			versions[v] = name
		}
	}
	sort.Strings(added)
	sort.Strings(kept)
	return added, kept, nil
}

// checkGoMigrations refuses a tree with a goose migration written in Go
// that the old build lacks: only SQL files carry over into the old build,
// so the schema it ran over would not be this tree's.
func checkGoMigrations(root, tree string) error {
	for _, dir := range compatMigrationDirs {
		pkg := filepath.Dir(dir)
		have, err := goMigrationVersions(filepath.Join(root, pkg))
		if err != nil {
			return err
		}
		old, err := goMigrationVersions(filepath.Join(tree, pkg))
		if err != nil {
			return err
		}
		for v := range have {
			if !old[v] {
				return errors.Errorf("mage db compat: %s has a Go migration (version %d) the old build lacks, and only SQL migrations carry over; check this one by hand", pkg, v)
			}
		}
	}
	return nil
}

// goMigrationVersions is the version of each goose Go migration the
// package at dir declares.
func goMigrationVersions(dir string) (map[int64]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, m := range goMigrationRE.FindAllSubmatch(b, -1) {
			v, err := strconv.ParseInt(string(m[1]), 10, 64)
			if err != nil {
				return nil, err
			}
			out[v] = true
		}
	}
	return out, nil
}
