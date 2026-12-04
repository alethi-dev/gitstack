package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The storage core's debugging views: explain, doctor and history. Each is one GET to the server's admin API, so it works against
// any environment gsadmin can reach (the sandbox, prod) and changes
// nothing. Each problem line ends with the command to run and the guide
// section to read.

func storageInspectCommands() []*cli.Command {
	return []*cli.Command{
		{
			Name:      "explain",
			Usage:     "One repo in plain language: its state and why, checks, lease, packs, waiting pushes, and what to do about each problem",
			ArgsUsage: "<ns/name>",
			Flags: []cli.Flag{
				&cli.BoolFlag{Name: "verbose", Aliases: []string{"v"}, Usage: "the deep dive: every ref, pack row, bucket file, upload and sweep claim"},
			},
			Action: storageExplainAction,
		},
		{
			Name:   "doctor",
			Usage:  "Check every storage invariant across all repos and print each problem with its fix; exits non-zero unless healthy. Read only",
			Action: storageDoctorAction,
		},
		{
			Name:      "history",
			Usage:     "A repo's timeline of versions: which refs each version set and when, with checks, swaps, deletes and pauses where recorded",
			ArgsUsage: "<ns/name>",
			Flags: []cli.Flag{
				&cli.StringFlag{Name: "since", Usage: "only what happened after this: a duration back from now (24h) or an RFC 3339 time"},
				&cli.StringFlag{Name: "ref", Usage: "only this ref's moves (main means refs/heads/main)"},
			},
			Action: storageHistoryAction,
		},
	}
}

func storageExplainAction(ctx context.Context, c *cli.Command) error {
	repo := strings.TrimSpace(c.Args().First())
	if repo == "" {
		return errors.New("usage: gsadmin storage explain [-v] <ns/name>")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	e, err := cl.StorageExplain(ctx, repo, c.Bool("verbose"))
	if err != nil {
		return inspectHint(err)
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, e)
	}
	renderExplain(w, e, time.Now())
	if n := failing(e.Problems); n > 0 {
		return fmt.Errorf("%d problems need a fix", n)
	}
	return nil
}

func storageDoctorAction(ctx context.Context, c *cli.Command) error {
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	d, err := cl.StorageDoctor(ctx)
	if err != nil {
		return inspectHint(err)
	}
	w := outWriter(c)
	if c.Bool("json") {
		if err := printJSON(w, d); err != nil {
			return err
		}
	} else {
		renderDoctor(w, d)
	}
	if len(d.Problems) > 0 {
		return fmt.Errorf("storage is not healthy: %d problems", len(d.Problems))
	}
	return nil
}

func storageHistoryAction(ctx context.Context, c *cli.Command) error {
	repo := strings.TrimSpace(c.Args().First())
	if repo == "" {
		return errors.New("usage: gsadmin storage history <ns/name> [--since 24h] [--ref <name>]")
	}
	cl, err := adminClient(ctx, c)
	if err != nil {
		return err
	}
	h, err := cl.StorageHistory(ctx, repo, c.String("since"), c.String("ref"))
	if err != nil {
		return inspectHint(err)
	}
	w := outWriter(c)
	if c.Bool("json") {
		return printJSON(w, h)
	}
	renderHistory(w, h, time.Now())
	return nil
}

// inspectHint explains the errors these views get from a server that
// cannot answer them: no storage view, or a server older than the views
// (a bare 404, where an unknown repo's carries the code repo_not_found).
func inspectHint(err error) error {
	var apiErr *adminclient.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == "" {
		return errors.New("this server has no storage explain, doctor or history routes: it runs a build from before them; deploy a newer one")
	}
	return storageOffHint(err)
}

// failing counts the problems that need a fix (not the warnings).
func failing(ps []gitserver.StorageProblem) int {
	n := 0
	for _, p := range ps {
		if p.Severity == gitserver.ProblemFail {
			n++
		}
	}
	return n
}

func renderExplain(w io.Writer, e *gitserver.StorageExplain, now time.Time) {
	st := e.Status
	fmt.Fprintf(w, "%s (%s): %s\n", repoLabel(st.Repo), st.Repo.ID, strings.ToUpper(string(st.State)))
	switch {
	case st.Reason != "":
		fmt.Fprintf(w, "  why: %s\n", st.Reason)
	case st.State == gitserver.StorageMatching:
		fmt.Fprintln(w, "  why: the truth holds the repo and no check failure stands")
	}
	if !e.Ready {
		renderProblems(w, e.Problems)
		return
	}
	if e.Stored {
		fmt.Fprintf(w, "  version %d, default branch %s; %d refs in the truth\n", st.Version, dash(e.DefaultBranch), st.Refs)
	} else {
		fmt.Fprintln(w, "  no rows in the storage")
	}
	c := e.Checks
	fmt.Fprintf(w, "  15-minute check: %s; full check: %s; failed checks ever: %d\n",
		checkLine(now, c.HasPassed, c.PassedAt, fmt.Sprintf("version %d", c.PassedVersion)),
		checkLine(now, c.HasFull, c.FullAt, fmt.Sprintf("swaps %d", c.FullSwaps)), c.Generation)
	if c.Failing {
		fmt.Fprintf(w, "  FAILING %s check (%s): %s\n", c.FailedKind, ago(now, c.FailedAt), firstLine(c.FailedError))
	}
	if l := e.Lease; l == nil {
		fmt.Fprintln(w, "  lease: free")
	} else {
		who := "another server"
		if l.Ours {
			who = "this server"
		}
		state := "expires in " + l.Expires.Sub(now).Round(time.Second).String()
		if !l.Live {
			state = "EXPIRED " + ago(now, l.Expires)
		}
		fmt.Fprintf(w, "  lease: held by %s (%s), epoch %d, %s\n", l.Holder, who, l.Epoch, state)
	}
	p := e.Packs
	fmt.Fprintf(w, "  packs: %d live (%s), %d replaced (%s); %d bucket files, %d unrecorded; %d unfinished uploads\n",
		p.Live, humanBytes(p.LiveBytes), p.Replaced, humanBytes(p.ReplacedBytes), p.Files, len(p.Unrecorded), len(p.Uploads))
	if p.ListError != "" {
		fmt.Fprintf(w, "  bucket: cannot list: %s\n", p.ListError)
	}
	renderReplays(w, e.Replays, now)
	fmt.Fprintf(w, "  anomalies: %d open\n", len(e.Anomalies))
	if pa := e.Pause; pa != nil && pa.Paused {
		fmt.Fprintf(w, "  deletes: PAUSED since %s by %s: %s\n", ago(now, pa.At), pa.By, pa.Reason)
	} else if pa != nil {
		fmt.Fprintln(w, "  deletes: allowed")
	}
	for _, a := range e.Anomalies {
		fmt.Fprintf(w, "\nanomaly %d: %s %s, was %s, seen %s\n  %s\n", a.ID, a.Kind, a.Ref, shortOID(a.Old), ago(now, a.Seen), a.Detail)
	}
	renderProblems(w, e.Problems)
	if e.Detail != nil {
		renderExplainDetail(w, e, now)
	}
}

// renderReplays prints a repo's pushes waiting for their replay.
func renderReplays(w io.Writer, pending []gitserver.StoragePendingPush, now time.Time) {
	if len(pending) == 0 {
		fmt.Fprintln(w, "  replays: no push waits for its replay")
		return
	}
	if len(pending) == 1 {
		fmt.Fprintln(w, "  replays: 1 push waits for its replay (its post-receive work never ran)")
	} else {
		fmt.Fprintf(w, "  replays: %d pushes wait for their replay (their post-receive work never ran)\n", len(pending))
	}
	for _, p := range pending {
		fmt.Fprintf(w, "    %s, made %s: %s\n", p.ID, ago(now, p.Created), strings.Join(p.Refs, ", "))
	}
}

func checkLine(now time.Time, ok bool, at time.Time, what string) string {
	switch {
	case ok:
		return "passed " + ago(now, at) + " (" + what + ")"
	case at.IsZero():
		return "never passed"
	}
	return "no pass stands (last " + ago(now, at) + ")"
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func renderProblems(w io.Writer, ps []gitserver.StorageProblem) {
	if len(ps) == 0 {
		fmt.Fprintln(w, "\nno problems")
		return
	}
	fmt.Fprintf(w, "\nproblems (%d):\n", len(ps))
	for _, p := range ps {
		who := ""
		if p.Repo.ID != "" {
			who = repoLabel(p.Repo) + ": "
		}
		fmt.Fprintf(w, "  %-4s  %s%s\n", strings.ToUpper(p.Severity), who, p.What)
		fmt.Fprintf(w, "        run:  %s\n", p.Fix)
		fmt.Fprintf(w, "        read: %s\n", p.Guide)
	}
}

func renderExplainDetail(w io.Writer, e *gitserver.StorageExplain, now time.Time) {
	d := e.Detail
	section := func(title string, n int) { fmt.Fprintf(w, "\n%s (%d)\n", title, n) }
	section("REFS", len(d.Refs))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  NAME\tTARGET\tVERSION\tCHANGED")
	for _, r := range d.Refs {
		target := shortOID(r.Target)
		if r.Target == "" {
			target = "(tombstone)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%d\t%s\n", r.Name, target, r.Version, ago(now, r.Changed))
	}
	tw.Flush()

	section("PACK ROWS", len(d.Packs))
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  FILE\tSEQ\tBYTES\tOBJECTS\tADDED\tREPLACED BY\tSWAP")
	for _, p := range d.Packs {
		by, swap := "-", "-"
		if p.ReplacedBy != "" {
			by, swap = shortFile(p.ReplacedBy)+" ("+ago(now, p.ReplacedAt)+")", fmt.Sprint(p.ReplacedSwap)
		}
		fmt.Fprintf(tw, "  %s\t%d\t%s\t%d\t%s\t%s\t%s\n", p.File, p.Seq, humanBytes(p.Bytes), p.Objects, ago(now, p.Added), by, swap)
	}
	tw.Flush()

	section("BUCKET FILES", len(d.Files))
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  KEY\tSIZE\tMODIFIED\tACCOUNTED FOR BY")
	for _, f := range d.Files {
		account := f.Account
		if account == gitserver.FileUnrecorded {
			account = "UNRECORDED"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", f.Key, humanBytes(f.Size), ago(now, f.Modified), account)
	}
	tw.Flush()

	section("UPLOAD RECORDS", len(d.Uploads))
	for _, u := range d.Uploads {
		fmt.Fprintf(w, "  %s  started %s\n", u.File, ago(now, u.At))
	}
	section("SWEEP CLAIMS", len(d.Sweeps))
	for _, s := range d.Sweeps {
		fmt.Fprintf(w, "  %s  claimed %s\n", s.File, ago(now, s.At))
	}

	c := e.Checks
	fmt.Fprintln(w, "\nREPO_CHECKS")
	fmt.Fprintf(w, "  generation %d; passed_version %s, passed_swaps %s, passed_at %s; full_swaps %s, full_at %s; due %v\n",
		c.Generation, orNull(c.HasPassed, fmt.Sprint(c.PassedVersion)), orNull(c.HasPassed, fmt.Sprint(c.PassedSwaps)), stamp(c.PassedAt),
		orNull(c.HasFull, fmt.Sprint(c.FullSwaps)), stamp(c.FullAt), c.Due)

}

func orNull(ok bool, v string) string {
	if !ok {
		return "NULL"
	}
	return v
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// shortFile shortens a pack file name, <sha1>-<ulid>, to its sha1's
// first 12 characters and the ULID.
func shortFile(f string) string {
	if sha, id, ok := strings.Cut(f, "-"); ok && len(sha) > 12 {
		return sha[:12] + "-" + id
	}
	return f
}

func renderDoctor(w io.Writer, d *gitserver.StorageDoctor) {
	failed := 0
	for _, c := range d.Checks {
		if !c.OK {
			failed++
		}
	}
	verdict := "healthy"
	if len(d.Problems) > 0 {
		verdict = "NOT HEALTHY"
	}
	fmt.Fprintf(w, "storage doctor: %s; %d checks, %d failed, %d problems\n\n", verdict, len(d.Checks), failed, len(d.Problems))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, c := range d.Checks {
		mark := "ok"
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", mark, c.Name, c.Detail)
	}
	tw.Flush()
	if len(d.Problems) > 0 {
		renderProblems(w, d.Problems)
	}
}

func renderHistory(w io.Writer, h *gitserver.StorageHistory, now time.Time) {
	fmt.Fprintf(w, "%s (%s): version %d\n", repoLabel(h.Repo), h.Repo.ID, h.Version)
	for _, v := range h.Versions {
		label := fmt.Sprintf("version %d", v.Version)
		var tags []string
		if v.Checked {
			tags = append(tags, "last passing check")
		}
		when := "time unknown"
		if !v.At.IsZero() {
			when = stamp(v.At) + " (" + ago(now, v.At) + ")"
		}
		fmt.Fprintf(w, "\n%s  %s", label, when)
		if len(tags) > 0 {
			fmt.Fprintf(w, "  [%s]", strings.Join(tags, ", "))
		}
		fmt.Fprintln(w)
		renderMoves(w, v.Moves)
		for _, p := range v.Packs {
			fmt.Fprintf(w, "  pack %s: %d objects, %s", shortFile(p.File), p.Objects, humanBytes(p.Bytes))
			if p.ReplacedBy != "" {
				fmt.Fprintf(w, ", replaced in swap %d", p.ReplacedSwap)
			}
			fmt.Fprintln(w)
		}
	}
	if len(h.Versions) == 0 {
		fmt.Fprintln(w, "\nno versions in range")
	}
	if len(h.Events) > 0 {
		fmt.Fprintln(w, "\nevents:")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, e := range h.Events {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t(%s)\n", stamp(e.At), e.Kind, capRunes(e.Detail, 120), e.Source)
		}
		tw.Flush()
	}
	if len(h.Notes) > 0 {
		fmt.Fprintln(w, "\nwhat this cannot show:")
		for _, n := range h.Notes {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
}

// capRunes shortens s to n runes, marking the cut.
func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}

// renderMoves prints ref moves, one line each: the ref, the value it
// holds and when its row was written.
func renderMoves(w io.Writer, moves []gitserver.StorageRefMove) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, m := range moves {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", m.Ref, newOID(m.New), stamp(m.At))
	}
	tw.Flush()
}

func newOID(oid string) string {
	if oid == "" {
		return "deleted"
	}
	return shortOID(oid)
}

func shortOID(oid string) string {
	switch {
	case oid == "":
		return "absent"
	case len(oid) > 12:
		return oid[:12]
	}
	return oid
}
