package policy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/cisetup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// IsRepoOwner reports whether u owns rec: a site admin, rec's recorded
// owner, an owner collaborator, or an owner or admin of the org that owns
// rec (u.OrgMemberships, which the caller loads with u). Every question of
// the landing policy and the land rights about whether someone owns a repo
// is answered by ownsRepo: here for a signed-in user, and through the
// org's member list (OrgApprovers) for anyone else.
func IsRepoOwner(rec *registry.Repo, u *users.User) bool {
	return ApproverOf(u).owns(rec)
}

// MayLGTMOwnerFile reports whether u's LGTM is taken on a review by
// authors that changes an owner-controlled file: u owns the repo, or every
// owner is one of the authors. Then no one can give the owner's LGTM, the
// only owner lands the change themselves (ApprovalStatus.SoleOwnerFix), and
// another writer's LGTM counts toward the rest of the policy. orgMembers
// is OrgApprovers' list and readErr its error: when the list could not be
// read, only an owner's LGTM is taken.
func MayLGTMOwnerFile(rec *registry.Repo, orgMembers []registry.OrgMember, readErr error, u *users.User, authors []string) bool {
	return IsRepoOwner(rec, u) || onlyAuthorsOwn(rec, orgMembers, readErr != nil, authors)
}

// ownsRepo is the rule for who owns rec: its recorded owner, an owner
// collaborator, or someone whose role in the org that owns rec (orgRole,
// "" for none) is owner or admin. Site admin is not an owner grant; the
// callers that let a site admin act as one say so.
func ownsRepo(rec *registry.Repo, ulid, orgRole string) bool {
	if rec == nil || ulid == "" {
		return false
	}
	return ulid == rec.OwnerULID || containsULID(rec.OwnerCollabs, ulid) || registry.OrgRoleOwnsRepos(orgRole)
}

// CanLandReview implements the repo role rule for landing an individual
// review: owners can land anyone's review; writers can land their own.
func CanLandReview(rec *registry.Repo, rev *store.Review, u *users.User, callerCanWrite bool) bool {
	if rec == nil || rev == nil || u == nil || u.ULID == "" || !callerCanWrite {
		return false
	}
	if IsRepoOwner(rec, u) {
		return true
	}
	// A contributor's lane is landed by a maintainer, never its author (who has
	// no write): any writer may start its land, which the approval policy still
	// gates.
	if refs.IsLaneKey(rev.BranchName) {
		return true
	}
	return rev.AuthorULID == u.ULID
}

// HasActiveOwnerLGTM reports whether state has an active LGTM from a repo
// owner who is none of the review's authors (ReviewAuthors). This is
// required for changes to the landing policy files (OwnerControlledPaths).
// orgMembers are the members of the org that owns rec (OrgApprovers), whose
// owners and admins own it.
func HasActiveOwnerLGTM(state map[string]projection.LGTM, rec *registry.Repo, orgMembers []registry.OrgMember, authors []string) bool {
	for reviewer, l := range state {
		if containsULID(authors, reviewer) || l.Status != "active" {
			continue
		}
		if isOwnerULID(rec, orgMembers, reviewer) {
			return true
		}
	}
	return false
}

// Approvers lists the users whose LGTM the approval policy counts on rec,
// each once: the repo's owner, then its owner collaborators, then its write
// collaborators in grant order, then orgMembers (OrgApprovers: the members
// of the org that owns rec, nil for a personal repo). A review's author is
// among them but never counts on their own review. Site admin is not an
// approver grant, so it puts no one here.
func Approvers(rec *registry.Repo, orgMembers []registry.OrgMember) []string {
	if rec == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{"": true}
	add := func(ulid string) {
		if !seen[ulid] {
			seen[ulid] = true
			out = append(out, ulid)
		}
	}
	for _, list := range [][]string{{rec.OwnerULID}, rec.OwnerCollabs, rec.WriteCollabs} {
		for _, ulid := range list {
			add(ulid)
		}
	}
	for _, m := range orgMembers {
		add(m.UserULID)
	}
	return out
}

// OrgApprovers lists the members of the org that owns rec whose LGTM the
// approval policy counts (ApprovalInput.OrgMembers), each with their org
// role: every member whose account exists and is not disabled. Any org
// role grants write on the org's repos (authz.CanWrite), and the policy
// counts a writer's LGTM; an owner or admin of the org also owns its repos
// (ownsRepo), so their LGTM is an owner's. A personal repo's namespace is
// never an org handle, so it lists no one. listMembers is the org
// membership store's ListByOrgChecked; with it or us nil, no one is
// listed. The members' accounts are read in one query
// (users.Store.ByULIDs), however many there are. A failed read of either
// is an error, never a shorter list: a caller counting the repo's owners
// must not take the members it could not see for none
// (ApprovalInput.OrgMembersUnread).
func OrgApprovers(ctx context.Context, rec *registry.Repo, listMembers func(ctx context.Context, orgHandle string) ([]registry.OrgMember, error), us users.Store) ([]registry.OrgMember, error) {
	if rec == nil || listMembers == nil || us == nil {
		return nil, nil
	}
	members, err := listMembers(ctx, rec.Namespace)
	if err != nil {
		return nil, fmt.Errorf("list org %s's members: %w", rec.Namespace, err)
	}
	ulids := make([]string, 0, len(members))
	for _, m := range members {
		if m.UserULID != "" {
			ulids = append(ulids, m.UserULID)
		}
	}
	if len(ulids) == 0 {
		return nil, nil
	}
	accounts, err := us.ByULIDs(ctx, ulids)
	if err != nil {
		return nil, fmt.Errorf("read org %s's members' accounts: %w", rec.Namespace, err)
	}
	var out []registry.OrgMember
	for _, m := range members {
		if u := accounts[m.UserULID]; m.UserULID != "" && u != nil && !u.Disabled {
			out = append(out, m)
		}
	}
	return out, nil
}

// OrgMembersKey is orgMembers as a string, each member's ULID and role, for
// a cache key: a role change changes it, as an owner's LGTM may then count.
func OrgMembersKey(orgMembers []registry.OrgMember) string {
	parts := make([]string, len(orgMembers))
	for i, m := range orgMembers {
		parts[i] = m.UserULID + ":" + m.Role
	}
	return strings.Join(parts, ",")
}

// orgRoleOf is ulid's role in orgMembers, "" when they are not listed.
func orgRoleOf(orgMembers []registry.OrgMember, ulid string) string {
	for _, m := range orgMembers {
		if m.UserULID == ulid && ulid != "" {
			return m.Role
		}
	}
	return ""
}

// isWriterOrOwnerULID reports whether rec grants ulid write or owner. An
// org member's write comes from the org instead (ApprovalInput.counts).
func isWriterOrOwnerULID(rec *registry.Repo, ulid string) bool {
	if ownsRepo(rec, ulid, "") {
		return true
	}
	return rec != nil && containsULID(rec.WriteCollabs, ulid)
}

// isOwnerULID reports whether ulid owns rec, reading their org role from
// orgMembers (OrgApprovers).
func isOwnerULID(rec *registry.Repo, orgMembers []registry.OrgMember, ulid string) bool {
	return ownsRepo(rec, ulid, orgRoleOf(orgMembers, ulid))
}

// OwnerControlledPaths are the files only a repo owner may change: a
// review touching any of them needs an owner LGTM to land. The landing
// policy must not be weakenable by a writer. policy.star is here, outside
// the script, because the rule that protects the rules can't live in the
// rules.
var OwnerControlledPaths = []string{PolicyPath, policyscript.Path}

// LegacyOwnersPath is where repo grants used to live. GitStack no longer
// reads it: grants are repo_grants rows (registry). The land and policy
// tests use the path to prove the file is ignored.
const LegacyOwnersPath = ".gitstack/owners.toml"

// LaneOwnerControlledDirs are owner-controlled in a contributor's lane only:
// a lane that changes anything under them needs an owner's LGTM to land.
// They define what CI runs (cisetup.PipelineDirs): landing pushes the base
// to the GitHub mirror, which runs the workflows it carries with the repo's
// secrets, and a Buildkite build reads its pipeline from the commit, so a
// writer's LGTM must not be enough to let a contributor's pipeline in.
var LaneOwnerControlledDirs = cisetup.PipelineDirs

// LaneOwnerControlledPaths are files outside LaneOwnerControlledDirs that
// are owner-controlled in a contributor's lane under any policy:
// Buildkite's other pipeline files (cisetup.PipelineFiles), and the trust
// list at the repo's root, so a contributor cannot vouch for themselves
// through a lane stack. The list under .github is covered by the directory,
// and one [vouch] file names elsewhere by LaneOwnerControlledFiles.
var LaneOwnerControlledPaths = append([]string{VouchFile}, cisetup.PipelineFiles...)

// LaneOwnerControlledFiles are the files outside LaneOwnerControlledDirs
// that are owner-controlled in a lane under the policy in policyBody (the
// base branch's .gitstack/policy.toml, nil for none):
// LaneOwnerControlledPaths, and the trust list [vouch] file names when it
// is somewhere else. The [vouch] table is read leniently, as the gate
// reads it, so a mistake elsewhere in the policy never unprotects the list.
func LaneOwnerControlledFiles(policyBody []byte) []string {
	paths := slices.Clone(LaneOwnerControlledPaths)
	v, has, _ := vouchFromBody(policyBody)
	if !has || v.File == "" || slices.Contains(paths, v.File) || inLaneOwnerControlledDir(v.File) {
		return paths
	}
	return append(paths, v.File)
}

// inLaneOwnerControlledDir reports whether path is one of
// LaneOwnerControlledDirs or under one.
func inLaneOwnerControlledDir(path string) bool {
	for _, dir := range LaneOwnerControlledDirs {
		if path == dir || strings.HasPrefix(path, dir+"/") {
			return true
		}
	}
	return false
}

// ReviewTouchesOwnersFile reports whether the review's latest patchset changes
// an owner-controlled policy file (OwnerControlledPaths) or, in a lane,
// anything under LaneOwnerControlledDirs or a LaneOwnerControlledFiles file
// of the policy on the review's base branch. The historical name is
// retained for API compatibility.
func ReviewTouchesOwnersFile(ctx context.Context, bare string, rev *store.Review) (bool, error) {
	paths := OwnerControlledPaths
	lane := rev != nil && refs.IsLaneKey(rev.BranchName)
	if lane {
		var policyBody []byte
		if rev.BaseBranch != "" {
			bodies, err := readFilesAt(ctx, bare, "refs/heads/"+rev.BaseBranch, PolicyPath)
			if err != nil {
				return false, err
			}
			policyBody = bodies[0]
		}
		paths = append(slices.Clone(paths), LaneOwnerControlledFiles(policyBody)...)
	}
	touches, err := reviewTouchesPaths(ctx, bare, rev, paths...)
	if err != nil || touches || !lane {
		return touches, err
	}
	return reviewTouchesDirs(ctx, bare, rev, LaneOwnerControlledDirs...)
}

// reviewTouchesDirs reports whether the review's latest patchset changes
// anything at or under one of dirs.
func reviewTouchesDirs(ctx context.Context, bare string, rev *store.Review, dirs ...string) (bool, error) {
	base, tip, _, err := latestSlice(ctx, bare, rev)
	if err != nil || tip == "" {
		return false, err
	}
	args := append([]string{"diff", "--no-ext-diff", "--no-textconv", "--name-only", base, tip, "--"}, dirs...)
	out, err := gitOut(ctx, bare, args...)
	if err != nil {
		return false, fmt.Errorf("diff %s for %s: %w", strings.Join(dirs, ", "), rev.ReviewID, err)
	}
	return out != "", nil
}

// ReviewTouchesPath reports whether the review's latest patchset changes path.
func ReviewTouchesPath(ctx context.Context, bare string, rev *store.Review, path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	return reviewTouchesPaths(ctx, bare, rev, path)
}

// reviewTouchesPaths reports whether the review's latest patchset changes
// any of paths, with one git diff. A patchset that records its base is
// immutable, so its answer is memoized: the dashboard and the review page
// ask for every open review on every view.
func reviewTouchesPaths(ctx context.Context, bare string, rev *store.Review, paths ...string) (bool, error) {
	if len(paths) == 0 {
		return false, nil
	}
	base, tip, memoable, err := latestSlice(ctx, bare, rev)
	if err != nil || tip == "" {
		return false, err
	}
	memoKey := ""
	if memoable {
		memoKey = bare + "\x00" + base + "\x00" + tip + "\x00" + strings.Join(paths, "\x00")
		if touches, ok := touchesMemo.get(memoKey); ok {
			return touches, nil
		}
	}
	// -z keeps git from C-quoting a path it prints (a non-ASCII name would
	// never compare equal), and :(literal) keeps a name with glob
	// characters from matching its siblings.
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "-M", "--name-status", "-z", base, tip, "--"}
	for _, p := range paths {
		args = append(args, ":(literal)"+p)
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
	if err != nil {
		return false, fmt.Errorf("diff owners path for %s: %w", rev.ReviewID, err)
	}
	rows, err := gitcmd.ParseNameStatusZ(out)
	if err != nil {
		return false, fmt.Errorf("diff owners path for %s: %w", rev.ReviewID, err)
	}
	touches := false
	for _, row := range rows {
		if slices.Contains(paths, row.Path) || (row.OldPath != "" && slices.Contains(paths, row.OldPath)) {
			touches = true
			break
		}
	}
	if memoKey != "" {
		touchesMemo.put(memoKey, touches)
	}
	return touches, nil
}

// latestSlice is the review's latest patchset as a base..tip range: its
// recorded base, else the merge base of its tip with the review's base
// branch. tip is "" (and err nil) when there is nothing to diff. memoable
// reports a recorded base, which makes the range immutable.
func latestSlice(ctx context.Context, bare string, rev *store.Review) (base, tip string, memoable bool, err error) {
	if bare == "" || rev == nil || len(rev.Patchsets) == 0 {
		return "", "", false, nil
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	if ps.TipSHA == "" {
		return "", "", false, nil
	}
	if ps.BaseSHA != "" {
		return ps.BaseSHA, ps.TipSHA, true, nil
	}
	if rev.BaseBranch == "" {
		return "", "", false, nil
	}
	// The base branch is a bare name from the review record. Always
	// prefix refs/heads/ and terminate options so the value can only be
	// read as a ref, never as a git option.
	resolved, err := gitOut(ctx, bare, "merge-base", "--end-of-options", ps.TipSHA, "refs/heads/"+rev.BaseBranch)
	if err != nil {
		return "", "", false, fmt.Errorf("resolve review base for %s: %w", rev.ReviewID, err)
	}
	return resolved, ps.TipSHA, false, nil
}

// ReviewChangedFiles lists the files the review's latest patchset changes
// against its base: the review's own slice, not the whole stack. A rename
// lists both paths, so moving a file out of a guarded directory still
// counts as changing it there. Memoized per patchset, like
// ReviewTouchesOwnersFile.
func ReviewChangedFiles(ctx context.Context, bare string, rev *store.Review) ([]string, error) {
	base, tip, memoable, err := latestSlice(ctx, bare, rev)
	if err != nil || tip == "" {
		return nil, err
	}
	memoKey := ""
	if memoable {
		memoKey = bare + "\x00" + base + "\x00" + tip
		if files, ok := filesMemo.get(memoKey); ok {
			return files, nil
		}
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", base, tip).Output()
	if err != nil {
		return nil, fmt.Errorf("list changed files for %s: %w", rev.ReviewID, err)
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	if memoKey != "" {
		filesMemo.put(memoKey, files)
	}
	return files, nil
}

// filesMemoMaxPaths bounds the changed-files memo by the paths it holds;
// it is cleared wholesale when full, which only costs a diff per review on
// the next view.
const filesMemoMaxPaths = 200_000

type filesMemoT struct {
	mu    sync.Mutex
	m     map[string][]string
	paths int
}

var filesMemo = &filesMemoT{m: map[string][]string{}}

func (f *filesMemoT) get(key string) ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[key]
	return v, ok
}

func (f *filesMemoT) put(key string, files []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paths+len(files) > filesMemoMaxPaths {
		f.m, f.paths = map[string][]string{}, 0
	}
	if _, ok := f.m[key]; !ok {
		f.paths += len(files)
	}
	f.m[key] = files
}

// touchesMemoMax bounds the memo; it is cleared wholesale when full, which
// only costs a diff per review on the next view.
const touchesMemoMax = 8192

type boolMemo struct {
	mu sync.Mutex
	m  map[string]bool
}

var touchesMemo = &boolMemo{m: map[string]bool{}}

func (b *boolMemo) get(key string) (bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v, ok := b.m[key]
	return v, ok
}

func (b *boolMemo) put(key string, v bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.m) >= touchesMemoMax {
		b.m = map[string]bool{}
	}
	b.m[key] = v
}

func gitOut(ctx context.Context, bare string, args ...string) (string, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func containsULID(s []string, target string) bool {
	for _, x := range s {
		if x == target {
			return true
		}
	}
	return false
}

func init() {
	gitcaches.Register(policyscript.ClearMemos)
	gitcaches.Register(func() {
		filesMemo.mu.Lock()
		filesMemo.m, filesMemo.paths = map[string][]string{}, 0
		filesMemo.mu.Unlock()
		touchesMemo.mu.Lock()
		clear(touchesMemo.m)
		touchesMemo.mu.Unlock()
		stackBaseMemo.mu.Lock()
		clear(stackBaseMemo.m)
		stackBaseMemo.mu.Unlock()
		changeMemo.mu.Lock()
		changeMemo.m, changeMemo.bytes = map[string]ReviewChange{}, 0
		changeMemo.mu.Unlock()
	})
}
