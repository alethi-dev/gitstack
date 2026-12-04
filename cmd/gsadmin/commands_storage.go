package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"
	"golang.org/x/term"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The storage core's operator commands (docs/operations/storage.md).
// status, check, maintain, the delete pause and bind go through the
// server; rebuild reads Postgres and the bucket directly, since its point
// is that those two alone hold every repo.

// newAdminClient is the HTTP admin client for env, trusting env's CA file
// alone when it names one (the sandbox's mkcert root CA).
func newAdminClient(env config.Env) *adminclient.Client {
	if env.CAFile != "" {
		gshttp.UseCAFile(env.CAFile)
	}
	return adminclient.New(env.Server, env.Token)
}

func storageCommand() *cli.Command {
	return &cli.Command{
		Name:  "storage",
		Usage: "The storage core: each repo's state, checks, maintenance, the delete pause and rebuilds",
		Commands: append([]*cli.Command{
			{
				Name:      "status",
				Usage:     "List each repo as matching, behind or mismatched, with the reason, its waiting pushes and last checks",
				ArgsUsage: "[ns/name]",
				Action:    storageStatusAction,
			},
			{
				Name:      "check",
				Usage:     "Check a repo, or every repo, now: a rebuild from Postgres and the bucket walked with git fsck",
				ArgsUsage: "[ns/name]",
				Flags:     []cli.Flag{&cli.BoolFlag{Name: "full", Usage: "a full git fsck (the daily check) instead of --connectivity-only (the 15-minute one); a full check of every repo counts as the day's run when it covers every repo the storage holds"}},
				Action:    storageCheckAction,
			},
			{
				Name:   "maintain",
				Usage:  "Run the storage core's maintenance jobs once: compaction, orphan sweep, tombstone cleanup, purge",
				Action: storageMaintainAction,
			},
			{
				Name:   "pause-deletes",
				Usage:  "Pause the storage's deleting jobs (orphan sweep, tombstone cleanup, purge); they log what they would delete",
				Flags:  []cli.Flag{&cli.StringFlag{Name: "reason", Required: true, Usage: "why, for the status and the audit log"}},
				Action: storagePauseDeletesAction,
			},
			{
				Name:   "resume-deletes",
				Usage:  "Show what the deleting jobs would delete, then, once confirmed, let them run again",
				Flags:  []cli.Flag{&cli.BoolFlag{Name: "yes", Usage: "resume without asking (still prints the pending deletions)"}},
				Action: storageResumeDeletesAction,
			},
			{
				Name:  "bind",
				Usage: "Link the storage's bucket to its database, once per environment; until then every delete is refused. Refuses when the two already name different ids, or when the bucket has a marker this database never made (see --adopt)",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "adopt", Usage: "make this database's binding from the bucket's existing marker; asks you to type the marker's id back"},
					&cli.StringFlag{Name: "yes-adopt", Usage: "adopt the bucket's marker with this id without asking (it must equal the marker's id)"},
					&cli.BoolFlag{Name: "force", Usage: "link a bucket that has no marker but already holds repo files"},
				},
				Action: storageBindAction,
			},
			{
				Name:      "rebuild",
				Usage:     "Build a fresh bare repo from Postgres and the bucket alone, and full-fsck it",
				ArgsUsage: "<ns/name | repo id> <dir>",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "database-url", Usage: "the storage's Postgres (default $" + refstore.URLEnv + ")"},
					&cli.StringFlag{Name: "objstore", Usage: "the bucket, file:///path or s3://bucket/prefix/ (default $" + objstore.URLEnv + "; S3 credentials from AWS_*)"},
				},
				Action: storageRebuildAction,
			},
		}, storageInspectCommands()...),
	}
}

func storageStatusAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	rep, err := cl.StorageStatus(ctx, c.Args().First())
	if err != nil {
		return err
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, rep)
	}
	renderStorageReport(w, rep, time.Now())
	if bad := notMatching(rep.Repos); bad > 0 {
		return fmt.Errorf("%d repos are not matching", bad)
	}
	return nil
}

func storageCheckAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	repos, err := cl.StorageCheck(ctx, c.Args().First(), c.Bool("full"))
	if err != nil {
		return storageOffHint(err)
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, map[string]any{"repos": repos})
	}
	renderStorageRepos(w, repos, time.Now())
	if bad := notMatching(repos); bad > 0 {
		return fmt.Errorf("%d repos are not matching", bad)
	}
	return nil
}

func storageMaintainAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	if err := cl.StorageMaintain(ctx); err != nil {
		return storageOffHint(err)
	}
	okf(c, "ran compaction, the orphan sweep, the tombstone cleanup and the purge")
	return nil
}

func storagePauseDeletesAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	p, err := cl.StoragePauseDeletes(ctx, c.String("reason"))
	if err != nil {
		return storageOffHint(err)
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, p)
	}
	renderPause(w, p, time.Now())
	return nil
}

func storageResumeDeletesAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	rep, err := cl.StorageStatus(ctx, "")
	if err != nil {
		return err
	}
	pending, err := cl.StoragePendingDeletes(ctx)
	if err != nil {
		return storageOffHint(err)
	}
	w := outWriter(c)
	renderPause(w, rep.DeletesPause, time.Now())
	renderPending(w, pending)
	if !c.Bool("yes") {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return errors.New("refusing to resume deletes without confirmation; read the list above, then pass --yes")
		}
		fmt.Fprint(os.Stderr, "Resume deletes? The jobs will delete the files above on their next runs. [y/N] ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("not resumed")
		}
	}
	was, err := cl.StorageResumeDeletes(ctx)
	if err != nil {
		return storageOffHint(err)
	}
	if !was.Paused {
		okf(c, "deletes were not paused; nothing to resume")
		return nil
	}
	okf(c, "deletes resumed (they were paused by %s: %s)", was.By, was.Reason)
	return nil
}

func storageBindAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	adopt := strings.TrimSpace(c.String("yes-adopt"))
	req := gitserver.StorageBindRequest{Adopt: adopt, Force: c.Bool("force")}
	b, err := cl.StorageBind(ctx, req)
	if adopt == "" && c.Bool("adopt") && adminclient.IsErrorCode(err, "marker_exists") {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return errors.New("refusing to adopt the bucket's marker without confirmation; pass --yes-adopt <the marker's id>")
		}
		fmt.Fprint(os.Stderr, "Adopting makes this database the owner of the bucket and of every file in it. Type the marker's id to adopt it: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if adopt = strings.TrimSpace(line); adopt == "" {
			return errors.New("not adopted")
		}
		req.Adopt = adopt
		b, err = cl.StorageBind(ctx, req)
	}
	if adminclient.IsErrorCode(err, "bucket_not_empty") {
		return fmt.Errorf("%w\nre-run with --force only if this bucket is meant for this database", err)
	}
	if adminclient.IsErrorCode(err, "binding_mismatch") {
		return fmt.Errorf("%w\nthe bucket and the database belong to different setups; check GITSTACK_DATABASE_URL and GITSTACK_OBJSTORE (docs/operations/storage.md)", err)
	}
	if err != nil {
		return storageOffHint(err)
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, b)
	}
	switch {
	case b.Adopted:
		okf(c, "linked: adopted the link id %s for database %s", b.ID, b.Identity)
	case b.WroteMarker && b.CreatedRow:
		okf(c, "linked: wrote the bucket's marker and the database's binding, id %s, database %s", b.ID, b.Identity)
	case b.WroteMarker:
		okf(c, "linked: wrote the bucket's marker with the database's binding id %s, database %s", b.ID, b.Identity)
	default:
		okf(c, "already linked, id %s, database %s", b.ID, b.Identity)
	}
	return nil
}

// renderPause prints the delete pause, loudly when it stands.
func renderPause(w io.Writer, p *gitserver.StoragePause, now time.Time) {
	switch {
	case p == nil:
	case p.Paused:
		fmt.Fprintf(w, "DELETES PAUSED since %s by %s: %s\n", ago(now, p.At), p.By, p.Reason)
		fmt.Fprintln(w, "  the orphan sweep, tombstone cleanup and purge delete nothing; resume with `gsadmin storage resume-deletes`")
	default:
		fmt.Fprintln(w, "deletes: allowed")
	}
}

// renderPending prints what the deleting jobs would delete.
func renderPending(w io.Writer, p *gitserver.StoragePending) {
	fmt.Fprintf(w, "pending deletions: %d files\n", p.Files)
	fmt.Fprintf(w, "  orphan sweep: %d files\n", len(p.Sweep))
	for _, k := range p.Sweep[:min(len(p.Sweep), 10)] {
		fmt.Fprintf(w, "    %s\n", k)
	}
	fmt.Fprintf(w, "  tombstone cleanup: %d replaced packs (2 files each)\n", len(p.Tombstones))
	for _, k := range p.Tombstones[:min(len(p.Tombstones), 10)] {
		fmt.Fprintf(w, "    %s\n", k)
	}
	fmt.Fprintf(w, "  purge: %d repos\n", len(p.Purge))
	for _, id := range slices.Sorted(maps.Keys(p.Purge)) {
		fmt.Fprintf(w, "    %s (%d files)\n", id, p.Purge[id])
	}
	for _, e := range p.Errors {
		fmt.Fprintf(w, "  could not work out: %s\n", e)
	}
}

func storageOffHint(err error) error {
	if adminclient.IsErrorCode(err, "storage_off") {
		return errors.New("this server has no storage view (a test server); the storage commands need a running server")
	}
	return err
}

func notMatching(repos []gitserver.StorageRepo) int {
	n := 0
	for _, r := range repos {
		if r.State != gitserver.StorageMatching && r.State != gitserver.StorageDeleted {
			n++
		}
	}
	return n
}

func renderStorageReport(w io.Writer, rep *gitserver.StorageReport, now time.Time) {
	if rep.Mode != "core" {
		fmt.Fprintln(w, "storage: off (this server has no storage view)")
		return
	}
	fmt.Fprintln(w, "storage core: on: Postgres and the bucket are the truth")
	if rep.Core == nil {
		// A server from before the core's view.
		fmt.Fprintln(w, "  this server's storage views do not read the core; gsadmin storage rebuild <repo id> reads the truth directly")
		return
	}
	renderStorageCore(w, rep, now)
}

// renderStorageCore prints the storage core's state below its header: the
// delete switches, this server's lease holder and caches, the pushes
// waiting for their replay, the scheduled jobs' last runs, then the repos.
func renderStorageCore(w io.Writer, rep *gitserver.StorageReport, now time.Time) {
	c := rep.Core
	fmt.Fprintf(w, "  this server writes as %s; leases held %d (%d this server's), %d expired\n",
		c.Holder, c.LeasesHeld, c.LeasesOurs, c.LeasesExpired)
	if r := c.Replays; r.Waiting > 0 {
		verb := "wait for their replay (their post-receive work never ran), the oldest since"
		if r.Waiting == 1 {
			verb = "waits for its replay (its post-receive work never ran), made"
		}
		fmt.Fprintf(w, "  replays: %s of %s %s %s\n",
			countOf(int64(r.Waiting), "push", "pushes"), countOf(int64(r.Repos), "repo", "repos"), verb, ago(now, r.Oldest))
	} else {
		fmt.Fprintln(w, "  replays: no push waits for its replay")
	}
	fmt.Fprintf(w, "  caches: %s in %s, of a %s budget; %d evicted (%s) since the server started\n",
		humanBytes(c.Cache.Bytes), countOf(c.Cache.Repos, "repo", "repos"), humanBytes(c.Cache.Budget), c.Cache.Evictions, humanBytes(int64(c.Cache.EvictedBytes)))
	runs := make([]string, 0, len(c.Schedules))
	for _, s := range c.Schedules {
		runs = append(runs, strings.ReplaceAll(s.Job, "_", " ")+" "+ago(now, s.LastRun))
	}
	fmt.Fprintf(w, "  last runs: %s\n", strings.Join(runs, ", "))
	fmt.Fprintln(w)
	if rep.DeletesPause != nil && rep.DeletesPause.Paused {
		renderPause(w, rep.DeletesPause, now)
		fmt.Fprintln(w)
	}
	if !rep.DeletesOn {
		fmt.Fprintln(w, "deletes off (this deployment): the orphan sweep, tombstone cleanup and purge run dry; GITSTACK_STORAGE_DELETES=on turns them on")
		fmt.Fprintln(w)
	}
	if !rep.Linked {
		fmt.Fprintf(w, "NOT LINKED: every delete is refused until `gsadmin storage bind` links the bucket to the database (%s)\n\n", rep.LinkError)
	}
	renderStorageRepos(w, rep.Repos, now)
}

// renderStorageRepos prints the repos' table and each one's problems.
func renderStorageRepos(w io.Writer, repos []gitserver.StorageRepo, now time.Time) {
	if len(repos) == 0 {
		fmt.Fprintln(w, "no repos")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tSTATE\tREFS\tVERSION\tWAITING REPLAY\tLAST CHECK\tLAST FULL CHECK")
	for _, r := range repos {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\t%s\n", repoLabel(r.Repo), r.State, r.Refs, r.Version,
			countOf(int64(r.PendingPushes), "push", "pushes"), ago(now, r.LastCheck), ago(now, r.LastFullCheck))
	}
	tw.Flush()
	for _, r := range repos {
		if r.Reason == "" && r.CheckError == "" {
			continue
		}
		fmt.Fprintf(w, "\n%s (%s): %s\n", repoLabel(r.Repo), r.State, r.Reason)
		if r.CheckError != "" && !strings.Contains(r.Reason, r.CheckError) {
			fmt.Fprintf(w, "  failing check: %s\n", r.CheckError)
		}
	}
}

func repoLabel(r gitserver.RepoID) string {
	if r.Name == "" {
		return r.ID
	}
	return r.String()
}

// countOf is n with one or many: "1 push", "2 pushes".
func countOf(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func ago(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t).Round(time.Second)
	if d < 0 {
		d = 0
	}
	return d.String() + " ago"
}

func storageRebuildAction(ctx context.Context, c *cli.Command) error {
	if c.Args().Len() != 2 {
		return errors.New("usage: gsadmin storage rebuild <ns/name | repo id> <dir>")
	}
	target, dir := c.Args().Get(0), c.Args().Get(1)
	dbURL := firstNonEmpty(c.String("database-url"), os.Getenv(refstore.URLEnv))
	objURL := firstNonEmpty(c.String("objstore"), os.Getenv(objstore.URLEnv))
	if dbURL == "" || objURL == "" {
		return fmt.Errorf("rebuild reads Postgres and the bucket directly: set --database-url and --objstore (or $%s and $%s)", refstore.URLEnv, objstore.URLEnv)
	}
	id := target
	if !ulid.Valid(target) {
		// A name: the server knows its id.
		cl, err := adminClient(ctx, c)
		if err != nil {
			return fmt.Errorf("%s is not a repo id, and naming a repo by ns/name asks the server: %w", target, err)
		}
		rep, err := cl.StorageStatus(ctx, target)
		if err != nil {
			return err
		}
		if len(rep.Repos) == 0 && rep.Mode == "core" {
			return fmt.Errorf("under the storage core the server lists no storage status for %s yet; pass its repo id, the name of its folder (gitstack-server dev repo-path in a sandbox)", target)
		}
		if len(rep.Repos) == 0 {
			return fmt.Errorf("the server reports no storage status for %s", target)
		}
		id = rep.Repos[0].Repo.ID
	}
	refs, err := refstore.Connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer refs.Close()
	objs, err := objstore.Open(objURL, os.Getenv)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	rep, err := repocache.Rebuild(ctx, refs, objs, id, abs)
	if err != nil {
		return err
	}
	w := outWriter(c)
	fmt.Fprintf(w, "rebuilt %s (%s) into %s from Postgres and the bucket alone:\n  %d refs, %d packs, version %d, HEAD %s; git fsck --full clean\n",
		target, id, abs, rep.Refs, rep.Packs, rep.Version, rep.Head)
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
