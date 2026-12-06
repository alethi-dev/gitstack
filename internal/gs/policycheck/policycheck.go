// Package policycheck implements `gs policy check`: it runs the working
// tree's .gitstack/policy.star against each review of the current stack,
// built from the local clone, and prints what each review would need
// (docs/design/2026-12-03-policy-star.md,
// docs/design/2026-12-05-policy-star-checks.md); or, for a local branch or
// tag, the checks push(p) would run. It is read-only and needs no server:
// nothing is judged, since there are no LGTMs or check results locally
// (every r.checks entry reads as "none"), so only a script that fails to
// compile or run is a failure.
package policycheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/stack"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/policyscript/policygit"
)

// ErrFailed is Run's error when the script failed to compile or failed on
// a review. The output already says how, so the caller only exits non-zero.
var ErrFailed = errors.New("policy.star failed")

// EvalArg is gs's hidden child mode: `gs __policy-eval` runs
// policyscript.EvalMain. A policy.star in a clone may be anyone's (a
// branch just checked out), so gs runs it as the server does, in a child
// process capped in memory and time (UseChildProcess).
const EvalArg = "__policy-eval"

// UseChildProcess sends this process's policy.star evaluations to a
// child of the gs binary at exe.
// Each review keeps the server's time limit, but the whole stack shares
// no budget: policyscript.DefaultBudget protects a shared server's slots,
// and gs judges one stack for the person who asked.
func UseChildProcess(exe string) {
	policyscript.UseEvaluator(&policyscript.Subprocess{Path: exe, Args: []string{EvalArg}, Budget: localBudget})
}

// localBudget bounds one gs policy check: far more than a stack of sound
// reviews takes, and the user can stop it sooner.
const localBudget = 30 * time.Minute

// Options configure one check.
type Options struct {
	// Workdir is any directory in the clone.
	Workdir string
	// Agent evaluates the reviews as if an agent token pushed them.
	Agent bool
	// Handle is the signed-in account's handle, "" when unknown. It is the
	// reviews' author, except on another user's lane, and the pusher.
	Handle string
	// Push is a local branch or tag to run push(p) for, against its
	// remote counterpart, in place of checking the stack.
	Push string
}

// review is one review of the stack to check, or the uncovered commits
// above its top review (ID "").
type review struct {
	ID, Title string
	Base, Tip string
}

// outcome is one review's run.
type outcome struct {
	review
	Result policyscript.Result
	Err    error
}

// Run checks the stack in opts.Workdir and prints the outcome to r. It
// returns ErrFailed when the script failed on any review.
func Run(ctx context.Context, r *render.Renderer, opts Options) error {
	root, err := gitcmd.WorktreeRoot(opts.Workdir)
	if err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(policyscript.Path)))
	if errors.Is(err, fs.ErrNotExist) {
		return writeMissing(r)
	}
	if err != nil {
		return err
	}
	if compileErr := policyscript.Check(ctx, src); compileErr != nil {
		var e *policyscript.Error
		if !errors.As(compileErr, &e) {
			return compileErr
		}
		return writeCompileError(r, compileErr)
	}
	if opts.Push != "" {
		return runPush(ctx, r, root, src, opts)
	}
	branch, err := manifest.CurrentBranch(ctx, root)
	if err != nil {
		return err
	}
	m, err := manifest.LoadForBranch(root, branch)
	if errors.Is(err, manifest.ErrNotFound) {
		m, err = nil, nil
	}
	if err != nil {
		return err
	}
	base := stackbase.ForManifest(ctx, root, "origin", branch, m)
	reviews, stackBase, err := stackReviews(ctx, root, base, m)
	if err != nil {
		return err
	}
	gitDir, err := gsstate.ResolveGitDir(root)
	if err != nil {
		return err
	}
	shared := baseInput(ctx, root, branch, base, opts)

	ins := make([]policyscript.Input, 0, len(reviews))
	for _, rv := range reviews {
		change, err := policygit.Build(ctx, gitDir, rv.Base, rv.Tip, stackBase)
		if err != nil {
			return err
		}
		in := shared
		in.ID, in.Title, in.Change = rv.ID, rv.Title, change
		ins = append(ins, in)
	}
	outs := make([]outcome, 0, len(reviews))
	for i, o := range policyscript.RunAll(ctx, src, ins) {
		if o.Err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		outs = append(outs, outcome{review: reviews[i], Result: o.Result, Err: o.Err})
	}
	if err := write(r, branch, outs); err != nil {
		return err
	}
	for _, o := range outs {
		if o.Err != nil {
			return ErrFailed
		}
	}
	return nil
}

// baseInput is the part of the Input every review of the stack shares.
func baseInput(ctx context.Context, root, branch, base string, opts Options) policyscript.Input {
	in := policyscript.Input{Base: base, Branch: branch, Agent: opts.Agent}
	author := opts.Handle
	if t := lane.For(ctx, root, branch); t.IsLane() {
		in.IsLane = true
		// The lane is the signed-in user's own only in their contributor
		// clone; a maintainer's checkout of someone's lane knows the
		// owner's id, not their handle.
		if t.Lane == lane.Contributor(ctx, root) && opts.Handle != "" {
			in.Branch = "@" + opts.Handle + "/" + branch
		} else {
			author = ""
		}
	}
	in.Author = policyscript.Author{Handle: author, Agent: opts.Agent}
	in.Authors = []policyscript.Author{in.Author}
	return in
}

// stackReviews lists the stack's reviews bottom-up with their slices, then
// the uncovered commits above the top review as one more, and returns the
// stack's base commit: the merge-base of the stack with its base branch,
// base. Titles are the subject of each slice's first commit; the server's
// titles are not read.
func stackReviews(ctx context.Context, root, base string, m *manifest.Manifest) ([]review, string, error) {
	commits, err := stack.CollectCommits(ctx, root, m)
	if err != nil {
		return nil, "", err
	}
	if len(commits) == 0 {
		return nil, "", nil
	}
	tip := commits[len(commits)-1].SHA
	stackBase, err := mergeBase(ctx, root, tip, base)
	if err != nil {
		return nil, "", err
	}
	firstSubject := map[string]string{}
	var uncovered []stack.CommitInfo
	for _, c := range commits {
		if c.ReviewID == "" {
			uncovered = append(uncovered, c)
			continue
		}
		if _, ok := firstSubject[c.ReviewID]; !ok {
			firstSubject[c.ReviewID] = c.Subject
		}
	}
	var out []review
	prev := stackBase
	if m != nil {
		for _, row := range m.Reviews {
			out = append(out, review{ID: row.ReviewID, Title: firstSubject[row.ReviewID], Base: prev, Tip: row.TipSHA})
			prev = row.TipSHA
		}
	}
	if len(uncovered) > 0 {
		out = append(out, review{Title: uncovered[0].Subject, Base: prev, Tip: tip})
	}
	return out, stackBase, nil
}

// mergeBase is where the stack at tip leaves its base branch: the
// merge-base with origin/<base>, else with the local <base>, as `gs stack
// --commits` walks it.
func mergeBase(ctx context.Context, root, tip, base string) (string, error) {
	for _, ref := range []string{"refs/remotes/origin/" + base, "refs/heads/" + base} {
		out, err := exec.CommandContext(ctx, "git", "-C", root, "merge-base", "--end-of-options", tip, ref).Output()
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}
	return "", fmt.Errorf("could not find where the stack leaves %s", base)
}

// pushTarget is the ref update a --push check runs push(p) on.
type pushTarget struct {
	// Base is where the change starts: Before, or for a ref the remote
	// doesn't have, where it leaves the default branch; "" when neither
	// is known, and the change is then empty.
	Base string
	In   policyscript.PushInput
}

// runPush runs push(p) for opts.Push and prints the checks it asks for.
func runPush(ctx context.Context, r *render.Renderer, root string, src []byte, opts Options) error {
	t, err := resolvePush(ctx, root, opts.Push)
	if err != nil {
		return err
	}
	t.In.Pusher = policyscript.Author{Handle: opts.Handle, Agent: opts.Agent}
	if t.Base != "" {
		gitDir, err := gsstate.ResolveGitDir(root)
		if err != nil {
			return err
		}
		if t.In.Change, err = policygit.Build(ctx, gitDir, t.Base, t.In.SHA, t.Base); err != nil {
			return err
		}
	}
	res, runErr := policyscript.RunPush(ctx, src, t.In)
	if runErr != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err := writePush(r, t.In, res, runErr); err != nil {
		return err
	}
	if runErr != nil {
		return ErrFailed
	}
	return nil
}

// resolvePush finds the local ref name names (a full ref, else a branch,
// else a tag) and the update pushing it would make: its kind, and its
// remote counterpart's commit as Before. A branch's counterpart is its
// remote-tracking ref; a clone keeps none for tags, so a tag reads as new.
func resolvePush(ctx context.Context, root, name string) (pushTarget, error) {
	cands := []string{"refs/heads/" + name, "refs/tags/" + name}
	if strings.HasPrefix(name, "refs/") {
		cands = []string{name}
	}
	var t pushTarget
	for _, ref := range cands {
		if sha, ok := revParse(ctx, root, ref); ok {
			t.In.Ref, t.In.SHA = ref, sha
			break
		}
	}
	if t.In.Ref == "" {
		return t, fmt.Errorf("no local branch or tag named %s", name)
	}
	def := lane.DefaultBranch(ctx, root, "origin")
	switch {
	case strings.HasPrefix(t.In.Ref, "refs/tags/"):
		t.In.Kind = policyscript.PushTag
	case t.In.Ref == "refs/heads/"+def:
		t.In.Kind = policyscript.PushBase
	default:
		t.In.Kind = policyscript.PushBranch
	}
	if b, ok := strings.CutPrefix(t.In.Ref, "refs/heads/"); ok {
		if sha, ok := revParse(ctx, root, "refs/remotes/origin/"+b); ok {
			t.In.Before = sha
		}
	}
	t.Base = t.In.Before
	if t.Base == "" {
		// A new ref: its change is what it adds over the default branch.
		if mb, err := mergeBase(ctx, root, t.In.SHA, def); err == nil {
			t.Base = mb
		}
	}
	return t, nil
}

// revParse is the commit ref names, ok false when it names none.
func revParse(ctx context.Context, root, ref string) (string, bool) {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}").Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// reportJSON is the --json document.
type reportJSON struct {
	// Policy is false when the working tree has no policy.star.
	Policy bool `json:"policy"`
	// Error is the script's compile error; reviews is then empty.
	Error   string       `json:"error,omitempty"`
	Reviews []reviewJSON `json:"reviews"`
	// Push is push(p)'s run, with --push.
	Push *pushJSON `json:"push,omitempty"`
}

type pushJSON struct {
	Ref    string `json:"ref"`
	Kind   string `json:"kind"`
	Before string `json:"before"`
	SHA    string `json:"sha"`
	// Checks are what push(p) asks to run.
	Checks []reqJSON `json:"checks"`
	Prints []string  `json:"prints"`
	Error  string    `json:"error,omitempty"`
}

type reviewJSON struct {
	// ReviewID is "" for the uncovered commits.
	ReviewID     string    `json:"review_id"`
	Uncovered    bool      `json:"uncovered,omitempty"`
	Title        string    `json:"title"`
	Requirements []reqJSON `json:"requirements"`
	Warnings     []string  `json:"warnings"`
	Prints       []string  `json:"prints"`
	// Pending are the checks review(r) read before they finished: the
	// verdict waits on them.
	Pending []string `json:"pending"`
	Error   string   `json:"error,omitempty"`
}

// reqJSON is a requirement as policyscript marshals it, plus its rendering.
type reqJSON struct {
	policyscript.Requirement
	Text string `json:"text"`
}

func writeMissing(r *render.Renderer) error {
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(reportJSON{Reviews: []reviewJSON{}})
	}
	_, err := fmt.Fprintf(r.Out(), "no %s in the working tree; nothing to check\n", policyscript.Path)
	return err
}

// messageText is a block's or warn's message with its path and detail:
// "Migration edited: db/migrations/0001_init.sql (Migrations are
// append-only.)".
func messageText(req policyscript.Requirement) string {
	s := req.Message
	if req.Path != "" {
		s += ": " + req.Path
	}
	if req.Detail != "" {
		s += " (" + req.Detail + ")"
	}
	return s
}

// sourceLine is the line of policy.star a failure points at, "" when it
// has none.
func sourceLine(err error) string {
	var e *policyscript.Error
	if !errors.As(err, &e) {
		return ""
	}
	return strings.TrimSpace(e.Line)
}

func writeCompileError(r *render.Renderer, err error) error {
	var werr error
	if r.JSON() {
		werr = json.NewEncoder(r.Out()).Encode(reportJSON{Policy: true, Error: err.Error(), Reviews: []reviewJSON{}})
	} else {
		_, werr = fmt.Fprintf(r.Out(), "%s %s\n", r.Bad(label("error")), render.SafeLine(err.Error()))
		if src := sourceLine(err); werr == nil && src != "" {
			_, werr = fmt.Fprintf(r.Out(), "%s %s\n", label(""), r.Dim(render.SafeLine(src)))
		}
	}
	if werr != nil {
		return werr
	}
	return ErrFailed
}

func write(r *render.Renderer, branch string, outs []outcome) error {
	if r.JSON() {
		doc := reportJSON{Policy: true, Reviews: make([]reviewJSON, 0, len(outs))}
		for _, o := range outs {
			doc.Reviews = append(doc.Reviews, toJSON(o))
		}
		return json.NewEncoder(r.Out()).Encode(doc)
	}
	if len(outs) == 0 {
		_, err := fmt.Fprintf(r.Out(), "%s has no commits above its base; nothing to check\n", render.SafeLine(branch))
		return err
	}
	var b strings.Builder
	for _, o := range outs {
		writeReview(&b, r, o)
	}
	_, err := io.WriteString(r.Out(), b.String())
	return err
}

func toJSON(o outcome) reviewJSON {
	out := reviewJSON{
		ReviewID:     o.ID,
		Uncovered:    o.ID == "",
		Title:        o.Title,
		Requirements: []reqJSON{},
		Warnings:     []string{},
		Prints:       append([]string{}, o.Result.Prints...),
		Pending:      append([]string{}, o.Result.Pending...),
	}
	for _, req := range o.Result.Requirements {
		if req.Kind == policyscript.KindWarn {
			out.Warnings = append(out.Warnings, req.Message)
			continue
		}
		out.Requirements = append(out.Requirements, reqJSON{Requirement: req, Text: req.String()})
	}
	if o.Err != nil {
		out.Error = o.Err.Error()
	}
	return out
}

// label pads a line's label so the text after it lines up.
func label(s string) string { return fmt.Sprintf("%-6s", s) }

func writeReview(b *strings.Builder, r *render.Renderer, o outcome) {
	id := r.ID(o.ID)
	if o.ID == "" {
		id = r.Dim("(uncovered)")
	}
	b.WriteString(id)
	if o.Title != "" {
		b.WriteString("  " + render.SafeLine(o.Title))
	}
	b.WriteByte('\n')
	line := func(lbl, text string) {
		b.WriteString("  " + lbl + " " + text + "\n")
	}
	for _, p := range o.Result.Prints {
		for _, l := range strings.Split(p, "\n") {
			line(r.Dim(label("print")), render.SafeLine(l))
		}
	}
	if o.Err != nil {
		line(r.Bad(label("error")), render.SafeLine(o.Err.Error()))
		if src := sourceLine(o.Err); src != "" {
			line(label(""), r.Dim(render.SafeLine(src)))
		}
		return
	}
	for _, req := range o.Result.Requirements {
		// always(r)'s floor holds whatever a check reports.
		always := ""
		if req.Always {
			always = "  " + r.Dim("(always)")
		}
		switch req.Kind {
		case policyscript.KindBlock:
			line(r.Bad(label("blocks")), render.SafeLine(messageText(req))+always)
		case policyscript.KindWarn:
			line(r.Warn(label("warns")), render.SafeLine(messageText(req))+always)
		default:
			line(label("needs"), render.SafeLine(req.String())+always)
		}
	}
	if len(o.Result.Requirements) == 0 {
		line(label("needs"), r.Dim("nothing"))
	}
	if len(o.Result.Pending) > 0 {
		b.WriteString("  " + r.Warn("provisional: waits on "+render.SafeLine(strings.Join(o.Result.Pending, ", "))) + "\n")
	}
}

// writePush prints push(p)'s run on in: the ref and its update, what the
// script printed, and the checks it asks for, or its error.
func writePush(r *render.Renderer, in policyscript.PushInput, res policyscript.Result, runErr error) error {
	if r.JSON() {
		doc := pushJSON{Ref: in.Ref, Kind: in.Kind, Before: in.Before, SHA: in.SHA, Checks: []reqJSON{}, Prints: append([]string{}, res.Prints...)}
		for _, req := range res.Requirements {
			doc.Checks = append(doc.Checks, reqJSON{Requirement: req, Text: req.String()})
		}
		if runErr != nil {
			doc.Error = runErr.Error()
		}
		return json.NewEncoder(r.Out()).Encode(reportJSON{Policy: true, Reviews: []reviewJSON{}, Push: &doc})
	}
	var b strings.Builder
	update := short(in.SHA)
	if in.Before != "" {
		update = short(in.Before) + ".." + update
	}
	b.WriteString(r.ID(render.SafeLine(in.Ref)) + "  " + in.Kind + "  " + r.Dim(update) + "\n")
	line := func(lbl, text string) {
		b.WriteString("  " + lbl + " " + text + "\n")
	}
	for _, p := range res.Prints {
		for _, l := range strings.Split(p, "\n") {
			line(r.Dim(label("print")), render.SafeLine(l))
		}
	}
	switch {
	case runErr != nil:
		line(r.Bad(label("error")), render.SafeLine(runErr.Error()))
		if src := sourceLine(runErr); src != "" {
			line(label(""), r.Dim(render.SafeLine(src)))
		}
	case len(res.Requirements) == 0:
		line(label("runs"), r.Dim("nothing"))
	default:
		for _, req := range res.Requirements {
			line(label("runs"), render.SafeLine(req.String()))
		}
	}
	_, err := io.WriteString(r.Out(), b.String())
	return err
}

// short is a commit id cut to its usual short form.
func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
