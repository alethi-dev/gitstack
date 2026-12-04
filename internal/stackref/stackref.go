// Package stackref names a stack and its refs, for the server and gs
// alike. A stack lives on one of two kinds of branch:
//
//	refs/heads/<branch>                            an owner branch: maintainers' stacks
//	refs/lanes/<ulid>/<branch>                     a lane: a contributor's stack on a public repo
//	refs/gitstack/branches/<branch>/manifest       an owner branch's manifest
//	refs/gitstack/lanes/<ulid>/<branch>/manifest   a lane's manifest
//
// A lane is keyed by its owner's ULID, never the handle, so a re-registered
// or look-alike handle cannot inherit a lane.
//
// Review data and the API name a stack by its key, a single string: the
// branch name for an owner branch, "@<ulid>/<branch>" for a lane. "@" is
// outside the branch grammar (ValidBranchName), so a lane key can never be
// read as an owner branch.
package stackref

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

const (
	// LaneRefPrefix is the namespace of lane tips.
	LaneRefPrefix = "refs/lanes/"
	// LaneManifestRefPrefix is the namespace of lane manifests.
	LaneManifestRefPrefix = "refs/gitstack/lanes/"
	// BranchRefPrefix is the namespace of owner branch tips.
	BranchRefPrefix = "refs/heads/"
	// BranchManifestRefPrefix is the namespace of owner branch manifests.
	BranchManifestRefPrefix = "refs/gitstack/branches/"

	manifestRefSuffix = "/manifest"
	laneKeyPrefix     = "@"
)

// branchRe is the one branch-name rule for the server and gs
// (manifest.ValidBranchName delegates here). A leading dash is refused so a
// branch name can never be read as a git option when it reaches git
// positionally.
var branchRe = regexp.MustCompile(`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`)

// ValidBranchName reports whether branch is a name gitstack accepts for a
// stacked branch: non-empty, drawn from the conservative character set the
// manifest allows, and not starting with a dash. It is the check to run on
// any caller-supplied branch name before "refs/heads/" is prefixed and the
// value is handed to git.
func ValidBranchName(branch string) error {
	if branch == "" || !branchRe.MatchString(branch) {
		return fmt.Errorf("invalid branch %q", branch)
	}
	return nil
}

// ValidOwnerBranch validates branch as the <branch> of an owner stack's
// refs/gitstack/branches/<branch>/... refs: _next_push_id, the push
// counter's ref before the cutover, stays reserved.
func ValidOwnerBranch(branch string) error {
	if err := ValidBranchName(branch); err != nil {
		return err
	}
	if branch == "_next_push_id" {
		return fmt.Errorf("invalid branch %q", branch)
	}
	return nil
}

// Stack names one stack: an owner branch (Lane "") or a branch in the lane
// of the user whose ULID is Lane.
type Stack struct {
	// Lane is the lane owner's ULID; "" for an owner branch.
	Lane string
	// Branch is the branch name, the same grammar for both kinds.
	Branch string
}

// Owner is the stack on the owner branch refs/heads/<branch>.
func Owner(branch string) Stack { return Stack{Branch: branch} }

// Lane is the stack on branch in the lane of the user laneULID.
func Lane(laneULID, branch string) Stack { return Stack{Lane: laneULID, Branch: branch} }

// IsLane reports whether s is a contributor's lane stack.
func (s Stack) IsLane() bool { return s.Lane != "" }

// Validate checks both parts: a lane ULID in canonical form (ulid.Valid
// takes only upper case, so one lane has one spelling) and a branch name
// ValidBranchName accepts. An owner branch may not be the reserved
// _next_push_id.
func (s Stack) Validate() error {
	if s.IsLane() {
		if !ulid.Valid(s.Lane) {
			return fmt.Errorf("invalid lane owner %q", s.Lane)
		}
		return ValidBranchName(s.Branch)
	}
	return ValidOwnerBranch(s.Branch)
}

// Key is the string review data and the API name s by: the branch for an
// owner branch, "@<ulid>/<branch>" for a lane.
func (s Stack) Key() string {
	if s.IsLane() {
		return laneKeyPrefix + s.Lane + "/" + s.Branch
	}
	return s.Branch
}

// String is Key, for logs and errors.
func (s Stack) String() string { return s.Key() }

// TipRef is the ref holding s's branch tip.
func (s Stack) TipRef() string {
	if s.IsLane() {
		return LaneRefPrefix + s.Lane + "/" + s.Branch
	}
	return BranchRefPrefix + s.Branch
}

// ManifestRef is the ref whose blob is s's most recently accepted
// manifest.
func (s Stack) ManifestRef() string {
	if s.IsLane() {
		return LaneManifestRefPrefix + s.Lane + "/" + s.Branch + manifestRefSuffix
	}
	return BranchManifestRefPrefix + s.Branch + manifestRefSuffix
}

// ParseKey reads a stack key (Stack.Key) back and validates it.
func ParseKey(key string) (Stack, error) {
	rest, ok := strings.CutPrefix(key, laneKeyPrefix)
	if !ok {
		s := Owner(key)
		return s, s.Validate()
	}
	owner, branch, ok := strings.Cut(rest, "/")
	if !ok {
		return Stack{}, fmt.Errorf("invalid stack %q", key)
	}
	s := Lane(owner, branch)
	if err := s.Validate(); err != nil {
		return Stack{}, fmt.Errorf("invalid stack %q: %w", key, err)
	}
	return s, nil
}

// IsLaneKey reports whether key names a lane (or is shaped like one: an
// owner branch never starts with "@"). What must never happen to a lane,
// such as a push to the GitHub mirror, checks this.
func IsLaneKey(key string) bool { return strings.HasPrefix(key, laneKeyPrefix) }

// RefKind is which of a stack's refs a ref is.
type RefKind int

const (
	// TipRef is the stack's branch tip.
	TipRef RefKind = iota + 1
	// ManifestRef is the stack's manifest.
	ManifestRef
)

// ParseRef reads the stack a tip or manifest ref names. ok is false for a
// ref in none of the four namespaces; err is set for a ref in one of them
// whose ULID or branch is malformed.
func ParseRef(ref string) (s Stack, kind RefKind, ok bool, err error) {
	if branch, found := strings.CutPrefix(ref, BranchRefPrefix); found {
		return Owner(branch), TipRef, true, nil
	}
	if rest, found := strings.CutPrefix(ref, LaneRefPrefix); found {
		s, err := parseLanePath(ref, rest)
		return s, TipRef, true, err
	}
	if rest, found := strings.CutPrefix(ref, BranchManifestRefPrefix); found {
		branch, isManifest := strings.CutSuffix(rest, manifestRefSuffix)
		if !isManifest {
			return Stack{}, 0, false, nil
		}
		if branch == "" {
			return Stack{}, ManifestRef, true, fmt.Errorf("malformed manifest ref %q", ref)
		}
		return Owner(branch), ManifestRef, true, nil
	}
	if rest, found := strings.CutPrefix(ref, LaneManifestRefPrefix); found {
		path, isManifest := strings.CutSuffix(rest, manifestRefSuffix)
		if !isManifest {
			return Stack{}, ManifestRef, true, fmt.Errorf("malformed lane manifest ref %q", ref)
		}
		s, err := parseLanePath(ref, path)
		return s, ManifestRef, true, err
	}
	return Stack{}, 0, false, nil
}

// parseLanePath reads "<ulid>/<branch>", the part of a lane ref after its
// namespace prefix.
func parseLanePath(ref, path string) (Stack, error) {
	owner, branch, found := strings.Cut(path, "/")
	if !found {
		return Stack{}, fmt.Errorf("malformed lane ref %q: want <ulid>/<branch>", ref)
	}
	s := Lane(owner, branch)
	if err := s.Validate(); err != nil {
		return Stack{}, fmt.Errorf("malformed lane ref %q: %w", ref, err)
	}
	return s, nil
}

// LaneOwnerOfRef reports the lane owner's ULID when ref is in either lane
// namespace (tip or manifest), whatever the rest of it looks like; ok is
// false for any other ref. It is the access check's view of a ref: who
// owns the lane it would write into.
func LaneOwnerOfRef(ref string) (owner string, ok bool) {
	rest, found := strings.CutPrefix(ref, LaneRefPrefix)
	if !found {
		rest, found = strings.CutPrefix(ref, LaneManifestRefPrefix)
	}
	if !found {
		return "", false
	}
	owner, _, _ = strings.Cut(rest, "/")
	return owner, true
}
