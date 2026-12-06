package proposal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	trustdown "github.com/alethi-dev/gitstack/internal/vouch"
)

// Vouch edits (docs/design/2026-11-24-vouch.md): a writer's vouch, denounce
// or remove is a review editing the repo's trust list, authored by that
// writer, so the repo's approval rules apply to it as to any change. Each
// writer has one open vouch review, on VouchBranch(handle), and their later
// edits accumulate into it.

// VouchBranchPrefix starts every writer's reserved vouch branch.
const VouchBranchPrefix = "settings/vouch-"

// VouchBranch is the reserved branch handle's vouch edits accumulate on.
func VouchBranch(handle string) string { return VouchBranchPrefix + strings.ToLower(handle) }

// MaxVouchFileBytes is the largest trust list an edit rewrites, the gate's
// read limit.
const MaxVouchFileBytes = 1 << 20

// VouchAction is what an edit does to someone's entries.
type VouchAction string

const (
	VouchAdd      VouchAction = "vouch"
	VouchDenounce VouchAction = "denounce"
	VouchRemove   VouchAction = "remove"
)

// Refusals of a vouch edit that would change nothing.
var (
	ErrAlreadyVouched   = errors.New("proposal: already vouched")
	ErrAlreadyDenounced = errors.New("proposal: already denounced")
	ErrNotListed        = errors.New("proposal: not in the trust list")
	// ErrBadVouchEdit is an edit the file cannot hold: a reason on more
	// than one line, an entry that is not a handle, a list too large.
	ErrBadVouchEdit = errors.New("proposal: invalid vouch edit")
	// ErrVouchOn: the policy already has a [vouch] table.
	ErrVouchOn = errors.New("proposal: vouch is already on")
	// ErrPolicyInvalid: policy.toml is invalid, so it can't be rewritten
	// without losing rules; it is fixed first.
	ErrPolicyInvalid = errors.New("proposal: the landing policy is invalid")
)

// VouchEdit is one person's change in the trust list.
type VouchEdit struct {
	Action VouchAction
	// Entry is the handle written (VouchAdd, VouchDenounce) or removed.
	Entry trustdown.Handle
	// Also are the person's other names (an account goes by its GitHub
	// login and its handle): every entry under them is removed first, so a
	// vouch is never left behind a denounce under another name.
	Also []trustdown.Handle
	// Details is the vouch's details or the denounce's reason, public in
	// the file; one line.
	Details string
	// Name names the people in the review's title; nil names them as
	// written.
	Name Namer
}

// Namer names trust list entries for a review title, one name per line:
// "@alice" for an entry naming a GitStack account, else the entry. A nil
// Namer, or one that fails, names a GitHub entry by its login and any
// other by its platform:name.
type Namer func(ctx context.Context, lines []trustdown.Line) ([]string, error)

// names names lines with n, falling back to the entries as written.
func (n Namer) names(ctx context.Context, lines []trustdown.Line) []string {
	if n != nil && len(lines) > 0 {
		if out, err := n(ctx, lines); err == nil && len(out) == len(lines) {
			return out
		}
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		if !l.HasPlatform || l.Platform == trustdown.DefaultPlatform {
			out[i] = l.Username
		} else {
			out[i] = l.Handle().String()
		}
	}
	return out
}

func (e VouchEdit) names() []trustdown.Handle { return append([]trustdown.Handle{e.Entry}, e.Also...) }

// ValidVouchHandle checks a handle GitStack writes: a platform and a
// username of letters, digits, '.', '_' and '-', the username not starting
// with '-' (which the file reads as a denounce).
func ValidVouchHandle(h trustdown.Handle) error {
	ok := func(s string) bool {
		if s == "" || len(s) > 100 {
			return false
		}
		for _, r := range s {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
				return false
			}
		}
		return true
	}
	if !h.HasPlatform || !ok(h.Platform) || !ok(h.Username) || strings.HasPrefix(h.Username, "-") {
		return fmt.Errorf("%w: %q is not a platform:name handle", ErrBadVouchEdit, h.String())
	}
	return nil
}

// ValidVouchDetails checks a reason: one line, so it can never become an
// entry of its own (Vouch's own comment parser reads only a first line for
// the same reason).
func ValidVouchDetails(s string) error {
	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("%w: the reason must be one line", ErrBadVouchEdit)
	}
	if len(s) > 500 {
		return fmt.Errorf("%w: the reason is over 500 characters", ErrBadVouchEdit)
	}
	return nil
}

// apply is the edit on lines, or the refusal when it would change nothing.
func (e VouchEdit) apply(lines []trustdown.Line) ([]trustdown.Line, error) {
	var vouched, denounced, listed bool
	for _, h := range e.names() {
		switch trustdown.Check(lines, h, trustdown.DefaultPlatform) {
		case trustdown.StatusVouched:
			vouched, listed = true, true
		case trustdown.StatusDenounced:
			denounced, listed = true, true
		}
	}
	out := lines
	for _, h := range e.Also {
		out = trustdown.Remove(out, h, trustdown.DefaultPlatform)
	}
	switch e.Action {
	case VouchAdd:
		if vouched && !denounced {
			return nil, ErrAlreadyVouched
		}
		return trustdown.Add(out, e.Entry, trustdown.DefaultPlatform, e.Details), nil
	case VouchDenounce:
		if denounced {
			return nil, ErrAlreadyDenounced
		}
		return trustdown.Denounce(out, e.Entry, trustdown.DefaultPlatform, e.Details), nil
	case VouchRemove:
		if !listed {
			return nil, ErrNotListed
		}
		return trustdown.Remove(out, e.Entry, trustdown.DefaultPlatform), nil
	}
	return nil, fmt.Errorf("%w: unknown action %q", ErrBadVouchEdit, e.Action)
}

func (e VouchEdit) validate() error {
	if err := ValidVouchHandle(e.Entry); err != nil {
		return err
	}
	return ValidVouchDetails(e.Details)
}

// ProposeVouchEdit materializes (or updates) author's vouch review on
// VouchBranch(author.Handle): the trust list with edit applied. The review
// is authored by author. The list edited is the pending review's when one
// is open, so edits accumulate, else the base branch's; its path is the
// file [vouch] names, else the first default place that exists, else
// reviewpolicy.VouchWritePath. The review's title says what the whole
// pending change does against the base branch ("Vouch for @alice,
// denounce @bob").
func ProposeVouchEdit(ctx context.Context, git gitserver.Settings, rec *registry.Repo, edit VouchEdit, author *users.User) (Result, error) {
	if author == nil || author.Handle == "" {
		return Result{}, errors.New("proposal: author required")
	}
	if err := edit.validate(); err != nil {
		return Result{}, err
	}
	return proposeAs(ctx, git, rec, VouchBranch(author.Handle), author.ULID, true, func(sourceRev, baseTip string) ([]FileChange, string, error) {
		path, src, err := readVouchList(ctx, git, rec, sourceRev, sourceRev)
		if err != nil {
			return nil, "", err
		}
		next, err := edit.apply(src)
		if err != nil {
			return nil, "", err
		}
		change, err := describeAgainstBase(ctx, git, rec, sourceRev, baseTip, next, edit.Name)
		if err != nil {
			return nil, "", err
		}
		if change.Empty() {
			return nil, "", ErrNoChange
		}
		changes := []FileChange{{Path: path, Body: trustdown.Format(next)}}
		if change.TurnsOn {
			// Each patchset is the base plus the files it names, so the
			// pending switch-on's policy.toml goes along again.
			files, err := git.ReadConfig(ctx, repoID(rec), sourceRev, []string{reviewpolicy.PolicyPath})
			if err != nil {
				return nil, "", fmt.Errorf("proposal: read landing policy: %w", err)
			}
			changes = append(changes, FileChange{Path: reviewpolicy.PolicyPath, Body: files[reviewpolicy.PolicyPath]})
		}
		return changes, change.Title() + "\n\nRequested-by: " + author.Handle + " via vouch", nil
	})
}

// readVouchList reads the trust list at rev, where [vouch] at baseTip
// says it is: its path and lines (none for a list that does not exist yet).
func readVouchList(ctx context.Context, git gitserver.Settings, rec *registry.Repo, rev, baseTip string) (string, []trustdown.Line, error) {
	f, err := policyFileAt(ctx, git, rec, baseTip)
	if err != nil {
		return "", nil, fmt.Errorf("proposal: read landing policy: %w", err)
	}
	paths := reviewpolicy.VouchDefaultPaths
	if f.HasVouch {
		paths = f.Vouch.Paths()
	}
	files, err := git.ReadConfig(ctx, repoID(rec), rev, paths)
	if err != nil {
		return "", nil, fmt.Errorf("proposal: read trust list: %w", err)
	}
	for _, p := range paths {
		if body, ok := files[p]; ok {
			if len(body) > MaxVouchFileBytes {
				return "", nil, fmt.Errorf("%w: %s is over 1 MiB", ErrBadVouchEdit, p)
			}
			return p, trustdown.Parse(body), nil
		}
	}
	if f.HasVouch && f.Vouch.File != "" {
		return f.Vouch.File, nil, nil
	}
	return reviewpolicy.VouchWritePath, nil, nil
}

// VouchChange is what a vouch review does against its base branch.
type VouchChange struct {
	// TurnsOn: the review adds the [vouch] table; Require is what that
	// table gates.
	TurnsOn bool
	Require []string
	// Vouch, Denounce and Remove name the people the review vouches for,
	// denounces and drops from the list, in the list's order.
	Vouch, Denounce, Remove []string
}

// Empty reports a review that changes nothing about vouching.
func (c VouchChange) Empty() bool {
	return !c.TurnsOn && len(c.Vouch) == 0 && len(c.Denounce) == 0 && len(c.Remove) == 0
}

// Title is the review's title: "Require a vouch for lane stacks, vouch
// for @alice, @bob", "Vouch for @alice, denounce @carol". "" when Empty.
func (c VouchChange) Title() string {
	var parts []string
	if c.TurnsOn {
		parts = append(parts, "require a vouch for "+requireList(c.Require))
	}
	if len(c.Vouch) > 0 {
		parts = append(parts, "vouch for "+nameList(c.Vouch))
	}
	if len(c.Denounce) > 0 {
		parts = append(parts, "denounce "+nameList(c.Denounce))
	}
	if len(c.Remove) > 0 {
		parts = append(parts, "remove "+nameList(c.Remove))
	}
	if len(parts) == 0 {
		return ""
	}
	t := strings.Join(parts, ", ")
	return strings.ToUpper(t[:1]) + t[1:]
}

// DescribeVouchReview is what the vouch review whose tip is rev does
// against rec's base branch tip baseTip: whether it turns the gate on, and
// whom it vouches for, denounces and removes, named by name.
func DescribeVouchReview(ctx context.Context, git gitserver.Settings, rec *registry.Repo, rev, baseTip string, name Namer) (VouchChange, error) {
	_, next, err := readVouchList(ctx, git, rec, rev, rev)
	if err != nil {
		return VouchChange{}, err
	}
	return describeAgainstBase(ctx, git, rec, rev, baseTip, next, name)
}

// describeAgainstBase is the change of a review at rev whose list becomes
// next, against baseTip.
func describeAgainstBase(ctx context.Context, git gitserver.Settings, rec *registry.Repo, rev, baseTip string, next []trustdown.Line, name Namer) (VouchChange, error) {
	_, base, err := readVouchList(ctx, git, rec, baseTip, baseTip)
	if err != nil {
		return VouchChange{}, err
	}
	c := describeLists(ctx, base, next, name)
	basePolicy, err := policyFileAt(ctx, git, rec, baseTip)
	if err != nil {
		return VouchChange{}, fmt.Errorf("proposal: read landing policy: %w", err)
	}
	if !basePolicy.HasVouch && rev != baseTip {
		revPolicy, err := policyFileAt(ctx, git, rec, rev)
		if err != nil {
			return VouchChange{}, fmt.Errorf("proposal: read landing policy: %w", err)
		}
		if revPolicy.HasVouch {
			c.TurnsOn, c.Require = true, slices.Clone(revPolicy.Vouch.Require)
		}
	}
	return c, nil
}

// describeLists says what next changes against base, per person, in
// next's order. A person's other name dropped while they are vouched or
// denounced under one is not named again as a remove.
func describeLists(ctx context.Context, base, next []trustdown.Line, name Namer) VouchChange {
	key := func(l trustdown.Line) string {
		if !l.HasPlatform {
			return trustdown.DefaultPlatform + ":" + strings.ToLower(l.Username)
		}
		return strings.ToLower(l.Handle().String())
	}
	was := map[string]trustdown.Line{}
	for _, l := range trustdown.Entries(base) {
		if _, ok := was[key(l)]; !ok {
			was[key(l)] = l
		}
	}
	seen := map[string]bool{}
	var vouch, denounce, remove []trustdown.Line
	for _, l := range trustdown.Entries(next) {
		k := key(l)
		if seen[k] {
			continue
		}
		seen[k] = true
		if old, ok := was[k]; ok && old.Kind == l.Kind && old.Details == l.Details {
			continue
		}
		if l.Kind == trustdown.Denounced {
			denounce = append(denounce, l)
		} else {
			vouch = append(vouch, l)
		}
	}
	for _, l := range trustdown.Entries(base) {
		if k := key(l); !seen[k] {
			seen[k] = true
			remove = append(remove, l)
		}
	}
	// One lookup names everyone.
	all := slices.Concat(vouch, denounce, remove)
	names := name.names(ctx, all)
	var c VouchChange
	c.Vouch, c.Denounce = names[:len(vouch)], names[len(vouch):len(vouch)+len(denounce)]
	kept := map[string]bool{}
	for _, n := range names[:len(vouch)+len(denounce)] {
		kept[n] = true
	}
	for _, n := range names[len(vouch)+len(denounce):] {
		if !kept[n] {
			c.Remove = append(c.Remove, n)
		}
	}
	return c
}

// nameList names up to three people, then how many more.
func nameList(names []string) string {
	const shown = 3
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:shown], ", ") + " and " + strconv.Itoa(len(names)-shown) + " more"
}

// VouchOn is the settings page's Vouch switch: the [vouch] table to add
// and the people to vouch for in the same review, so the gate never
// closes on the contributors already at work.
type VouchOn struct {
	// Require are the surfaces to gate (reviewpolicy.VouchIssues,
	// VouchLanes).
	Require []string
	// Request is where unvouched people ask ("#1", an https URL), or "".
	Request string
	// Seed are the handles to vouch for.
	Seed []trustdown.Handle
	// Name names the people in the review's title, as VouchEdit's does.
	Name Namer
}

// ProposeVouchOn materializes (or updates) author's vouch review on
// VouchBranch(author.Handle) so it adds on's [vouch] table to policy.toml
// and vouches for on.Seed in the trust list (the first default place that
// exists, else reviewpolicy.VouchWritePath). Like every vouch review it is
// authored by the writer who asked, so the repo's rules apply to it
// honestly: policy.toml needs an owner's LGTM besides theirs, unless they
// land it as an owner. ErrVouchOn when the policy (or the pending review)
// already has [vouch]; ErrPolicyInvalid when policy.toml is invalid.
func ProposeVouchOn(ctx context.Context, git gitserver.Settings, rec *registry.Repo, on VouchOn, author *users.User) (Result, error) {
	if author == nil || author.Handle == "" {
		return Result{}, errors.New("proposal: author required")
	}
	v := reviewpolicy.Vouch{Require: slices.Clone(on.Require), RequireSet: true, Request: on.Request}
	if v.Require == nil {
		v.Require = []string{}
	}
	if err := reviewpolicy.ValidateVouch(v); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrBadVouchEdit, err)
	}
	for _, h := range on.Seed {
		if err := ValidVouchHandle(h); err != nil {
			return Result{}, err
		}
	}
	return proposeAs(ctx, git, rec, VouchBranch(author.Handle), author.ULID, true, func(sourceRev, baseTip string) ([]FileChange, string, error) {
		src, err := policyFileAt(ctx, git, rec, sourceRev)
		if err != nil {
			return nil, "", fmt.Errorf("proposal: read landing policy: %w", err)
		}
		if src.HasVouch {
			return nil, "", ErrVouchOn
		}
		if src.Invalid != nil {
			return nil, "", ErrPolicyInvalid
		}
		k := kept(src, rec.BaseBranch())
		k.Vouch = &v
		changes := []FileChange{{Path: reviewpolicy.PolicyPath, Body: reviewpolicy.Render(k)}}
		path, lines, err := readVouchList(ctx, git, rec, sourceRev, sourceRev)
		if err != nil {
			return nil, "", err
		}
		next := lines
		for _, h := range on.Seed {
			if trustdown.Check(next, h, trustdown.DefaultPlatform) == trustdown.StatusUnknown {
				next = trustdown.Add(next, h, trustdown.DefaultPlatform, "")
			}
		}
		_, base, err := readVouchList(ctx, git, rec, baseTip, baseTip)
		if err != nil {
			return nil, "", err
		}
		// Each patchset is the base plus the files it names, so the list
		// goes along whenever the review changes it, seeds or the writer's
		// earlier vouches.
		if !bytes.Equal(trustdown.Format(next), trustdown.Format(base)) {
			changes = append(changes, FileChange{Path: path, Body: trustdown.Format(next)})
		}
		change := describeLists(ctx, base, next, on.Name)
		change.TurnsOn, change.Require = true, v.Require
		return changes, change.Title() + "\n\nRequested-by: " + author.Handle + " via repo settings", nil
	})
}

// requireList says what a [vouch] require gates.
func requireList(require []string) string {
	var parts []string
	for _, r := range require {
		switch r {
		case reviewpolicy.VouchLanes:
			parts = append(parts, "lane stacks")
		case reviewpolicy.VouchIssues:
			parts = append(parts, "issues")
		}
	}
	if len(parts) == 0 {
		return "nothing (denounces only)"
	}
	return strings.Join(parts, " and ")
}

// kept is what a rewrite of the source policy.toml carries over: its
// [checks] enabled and dispatch, its [prune] globs, its [mirror] table,
// its [landing] on_red (only when the source set it, so a default is not
// written out), its [vouch] table and its [issues] require_fixes.
func kept(src reviewpolicy.File, defaultBranch string) reviewpolicy.Kept {
	k := reviewpolicy.Kept{
		ChecksEnabled: src.ChecksEnabledKey(),
		Dispatch:      src.Checks.Dispatch,
		PruneKeep:     src.PruneKeep,
		GitHubManaged: renderableManaged(src.GitHubManagedGlobs, defaultBranch),
		RequireFixes:  src.RequireFixes,
	}
	if src.HasPullRequests {
		k.PullRequests = src.PullRequests
	}
	if src.HasLanding {
		k.OnRed = src.OnRed
	}
	if src.HasVouch {
		// An invalid [vouch] table gates both surfaces; written back as
		// that closed gate, so an edit elsewhere never opens it.
		v := src.Vouch
		k.Vouch = &v
	}
	return k
}

// renderableManaged drops github_managed globs that match the default
// branch, which make policy.toml invalid.
func renderableManaged(globs []string, defaultBranch string) []string {
	var out []string
	for _, g := range globs {
		if ok, _ := path.Match(g, defaultBranch); !ok {
			out = append(out, g)
		}
	}
	return out
}

// policyFileAt is reviewpolicy.LoadFileAt read through the git side,
// policy.star included.
func policyFileAt(ctx context.Context, git gitserver.Settings, rec *registry.Repo, rev string) (reviewpolicy.File, error) {
	if rec == nil {
		return reviewpolicy.DefaultFile(), nil
	}
	files, err := git.ReadConfig(ctx, repoID(rec), rev, reviewpolicy.ConfigPaths)
	if err != nil {
		return reviewpolicy.File{}, fmt.Errorf("read landing policy: %w", err)
	}
	return reviewpolicy.FileFromConfig(files, rec), nil
}
