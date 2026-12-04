package socket

import (
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// Batch carries the (branch, manifest) tuple extracted from a receive-pack
// pre-receive batch. Either update may be nil when the push affects only
// one. The stack is an owner branch or a contributor's lane (refs.Stack).
type Batch struct {
	Branch   *Update // the stack's tip ref: refs/heads/<branch> or refs/lanes/<ulid>/<branch>
	Manifest *Update // its manifest ref: refs/gitstack/{branches,lanes/<ulid>}/<branch>/manifest
	// BranchOf is the key of the stack both updates belong to
	// (refs.Stack.Key): the branch name for an owner branch,
	// "@<ulid>/<branch>" for a lane. Review data keys the stack by it.
	BranchOf string
	// Tags are the refs/tags/* updates of a tag batch, in push order. A
	// tag batch carries nothing else: Branch and Manifest are nil and
	// BranchOf is "".
	Tags []Update
}

// IsTagBatch reports whether the batch is a tag push.
func (b Batch) IsTagBatch() bool { return len(b.Tags) > 0 }

// Stack is the stack the batch's updates belong to, read from BranchOf.
func (b Batch) Stack() refs.Stack {
	if s, err := refs.ParseStackKey(b.BranchOf); err == nil {
		return s
	}
	return refs.OwnerStack(b.BranchOf)
}

// preprocess inspects updates and returns a Batch + human-readable rejection
// reason. If the batch is malformed (tags mixed with other refs, mismatched
// stacks, a lane ref with a bad owner or branch, etc.), reason is non-empty
// and the caller rejects the push. Who may write a lane is the app's question
// (Callbacks.AuthorizePush, from the pushed refs); this checks only shape.
func preprocess(updates []Update) (Batch, string) {
	if b, msg, ok := preprocessTags(updates); ok {
		return b, msg
	}
	var b Batch
	set := func(s refs.Stack) string {
		if b.BranchOf != "" && b.BranchOf != s.Key() {
			return "remote: branch and manifest refs refer to different branches\n"
		}
		b.BranchOf = s.Key()
		return ""
	}
	for _, u := range updates {
		if s, kind, ok, err := refs.ParseStackRef(u.Ref); ok && kind == stackref.TipRef {
			if err != nil {
				return Batch{}, fmt.Sprintf("remote: refusing update to %s: %v\n", u.Ref, err)
			}
			if msg := rejectStackName(s, u); msg != "" {
				return Batch{}, msg
			}
			if b.Branch != nil {
				return Batch{}, "remote: pushing multiple branches in one push is unsupported\n"
			}
			cp := u
			b.Branch = &cp
			if msg := set(s); msg != "" {
				return Batch{}, msg
			}
			continue
		}
		if s, kind, ok, err := refs.ParseStackRef(u.Ref); ok && kind == stackref.ManifestRef {
			if err != nil {
				return Batch{}, fmt.Sprintf("remote: %v\n", err)
			}
			if msg := rejectStackName(s, u); msg != "" {
				return Batch{}, msg
			}
			if b.Manifest != nil {
				return Batch{}, "remote: multiple manifest updates in one push\n"
			}
			cp := u
			b.Manifest = &cp
			if msg := set(s); msg != "" {
				return Batch{}, msg
			}
			continue
		}
		return Batch{}, fmt.Sprintf("remote: refusing update to %s - only refs/heads/*, refs/tags/*, refs/lanes/<you>/* and their manifests are permitted\n", u.Ref)
	}
	if b.Branch == nil && b.Manifest == nil {
		return Batch{}, "remote: empty push batch\n"
	}
	return b, ""
}

// maxTagsPerPush caps the tags one push may create or delete.
const maxTagsPerPush = 100

// preprocessTags handles a push that names any refs/tags/* ref: ok is
// true when it did, and the batch (or the refusal) is the answer. A tag
// push is a batch of its own: every update must be a tag, at most
// maxTagsPerPush of them, each with a name no push may write refused
// here. What a tag may point at, and whether it exists already, is
// checkTagBatch's question, which reads the repo.
func preprocessTags(updates []Update) (Batch, string, bool) {
	tags := 0
	for _, u := range updates {
		if strings.HasPrefix(u.Ref, tagPrefix) {
			tags++
		}
	}
	if tags == 0 {
		return Batch{}, "", false
	}
	if tags != len(updates) {
		return Batch{}, "remote: error: a tag push carries only tags; push branches with gs push and tags with gs tag\n", true
	}
	if tags > maxTagsPerPush {
		return Batch{}, fmt.Sprintf("remote: error: a push carries at most %d tags; this one has %d\n", maxTagsPerPush, tags), true
	}
	b := Batch{Tags: make([]Update, 0, tags)}
	for _, u := range updates {
		if msg := rejectTagName(strings.TrimPrefix(u.Ref, tagPrefix), u); msg != "" {
			return Batch{}, msg, true
		}
		b.Tags = append(b.Tags, u)
	}
	return b, "", true
}

// tagPrefix is the namespace of tag refs.
const tagPrefix = "refs/tags/"

// rejectTagName refuses a tag name no push may create: one git's
// check-ref-format refuses (which covers "@{", git's reflog syntax) or a
// dash-leading one, shaped like a git option when it later reaches git as
// an argument. A delete is held only to the ref format, so a tag imported
// before these rules can still be removed. Returns "" when the name is
// fine.
func rejectTagName(name string, u Update) string {
	if !validRefFormat(tagPrefix + name) {
		return fmt.Sprintf("remote: error: tag_name: refusing tag name %q: not a valid git ref name\n", name)
	}
	if u.New == zeroSHA || ValidTagName(name) {
		return ""
	}
	return fmt.Sprintf("remote: error: tag_name: refusing tag name %q: tag names must not start with a dash\n", name)
}

// ValidTagName reports whether a push may create the tag name (the part
// after refs/tags/): git's ref name rule, and no leading dash. The API's
// tag creation checks it up front, so it refuses what a push would.
func ValidTagName(name string) bool {
	return validRefFormat(tagPrefix+name) && !strings.HasPrefix(name, "-")
}

// validRefFormat is git check-ref-format's rule for a full ref name, done
// in process (receive-pack already refuses a malformed ref; this holds a
// server push to the same rule): no component that is empty, starts with
// "." or ends with ".lock", no "..", "@{", control characters, space, "~",
// "^", ":", "?", "*", "[" or backslash, no trailing "/" or ".", and not the
// single name "@".
func validRefFormat(ref string) bool {
	if ref == "" || ref == "@" || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.Contains(ref, "@{") {
		return false
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return false
		}
	}
	for _, comp := range strings.Split(ref, "/") {
		if comp == "" || strings.HasPrefix(comp, ".") || strings.HasSuffix(comp, ".lock") {
			return false
		}
	}
	return true
}

// rejectStackName refuses a stack no push may write. An owner branch goes
// through rejectBranchName; a lane was validated whole when its ref was
// parsed (refs.Stack.Validate refuses a dash-leading branch), and is never
// mirrored, so the GitHub CI namespace does not apply to it.
func rejectStackName(s refs.Stack, u Update) string {
	if s.IsLane() {
		return ""
	}
	return rejectBranchName(s.Branch, u)
}

// rejectBranchName refuses a branch name no push may write: a dash-leading
// name, an "@"-leading one (lane keys, refused even to a delete), or one
// in the CI request or pull request namespace. Deleting a branch in either
// namespace stays allowed, so one that predates the reservation (e.g.
// imported from GitHub) can be removed. Returns "" when the update is fine.
func rejectBranchName(branch string, u Update) string {
	if msg := rejectDashBranch(branch); msg != "" {
		return msg
	}
	if refs.IsLaneKey(branch) {
		// "@<ulid>/<branch>" is how review data names a lane
		// (refs.Stack.Key); an owner branch spelled that way would share
		// a lane's records, even by deleting it (the delete would retire
		// the lane's description).
		return fmt.Sprintf("remote: refusing branch name %q: branch names must not start with @\n", branch)
	}
	if u.New == zeroSHA {
		return ""
	}
	if msg := rejectCIBranch(branch); msg != "" {
		return msg
	}
	return rejectPRBranch(branch)
}

// rejectPRBranch refuses a branch in the namespace GitHub pull requests are
// fetched into for review (gitserver.PRBranchPrefix). The materializer and
// eject own those refs and write them directly, never through a push, so a
// user push there would move a PR review's branch outside them, and the
// mirror never sends such a branch to GitHub. Returns "" when the name is
// fine.
func rejectPRBranch(branch string) string {
	if !gitserver.IsPRBranch(branch) {
		return ""
	}
	return fmt.Sprintf("remote: refusing branch name %q: %s is reserved for GitHub pull requests GitStack fetches for review\n", branch, gitserver.PRBranchPrefix)
}

// rejectCIBranch refuses a branch in the namespace on-demand CI runs push to
// on the GitHub mirror (gitserver.CIBranchPrefix). A user branch there
// would collide with, or be deleted as, a CI request branch. The root
// itself counts: a user branch named gitstack/ci would block every CI
// branch under it on GitHub. Returns "" when the name is fine.
func rejectCIBranch(branch string) string {
	if branch != strings.TrimSuffix(gitserver.CIBranchPrefix, "/") && !strings.HasPrefix(branch, gitserver.CIBranchPrefix) {
		return ""
	}
	return fmt.Sprintf("remote: refusing branch name %q: %s is reserved for CI runs (gs review ci)\n", branch, gitserver.CIBranchPrefix)
}

// rejectDashBranch refuses a branch name that starts with a dash. Plain
// receive-pack accepts refs/heads/-x (git only rejects a leading dash under
// check-ref-format --branch), so without this check a pusher could create a
// branch whose name is shaped like a git option and later reaches git as a
// positional argument. Returns "" when the name is fine.
func rejectDashBranch(branch string) string {
	if !strings.HasPrefix(branch, "-") {
		return ""
	}
	return fmt.Sprintf("remote: refusing branch name %q: branch names must not start with a dash\n", branch)
}

// rejectManagedBranchPush refuses any push (deletion included) to a branch
// .gitstack/policy.toml marks as GitHub-managed: GitHub owns it and
// GitStack only follows it.
func rejectManagedBranchPush(branch string) string {
	return fmt.Sprintf("remote: %s is managed on GitHub (.gitstack/policy.toml [mirror] github_managed); push it there\n", branch)
}

func rejectBaseBranchPush(ref string) string {
	return fmt.Sprintf("refusing direct push to %s: use gs submit\n", ref)
}

// zeroSHA is git's all-zero sentinel for create/delete updates.
const zeroSHA = "0000000000000000000000000000000000000000"

func isDelete(u *Update) bool { return u != nil && u.New == zeroSHA && u.Old != zeroSHA }
