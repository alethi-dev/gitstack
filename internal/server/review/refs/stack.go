package refs

import "github.com/alethi-dev/gitstack/internal/stackref"

// A stack lives on an owner branch or in a contributor's lane; package
// stackref names both and their refs, for the server and gs alike (the
// design is docs/design/2026-10-31-open-source.md, "Contributions:
// lanes"). Code that turns a stack key into a ref goes through
// ParseStackKey and the Stack's TipRef and ManifestRef (or StackTipRef),
// never "refs/heads/"+key.
const (
	// LaneRefPrefix is the namespace of lane tips.
	LaneRefPrefix = stackref.LaneRefPrefix
	// LaneManifestRefPrefix is the namespace of lane manifests.
	LaneManifestRefPrefix = stackref.LaneManifestRefPrefix
)

// Stack names one stack (stackref.Stack).
type Stack = stackref.Stack

// OwnerStack is the stack on the owner branch refs/heads/<branch>.
func OwnerStack(branch string) Stack { return stackref.Owner(branch) }

// LaneStack is the stack on branch in the lane of the user laneULID.
func LaneStack(laneULID, branch string) Stack { return stackref.Lane(laneULID, branch) }

// ParseStackKey reads a stack key (Stack.Key) back and validates it.
func ParseStackKey(key string) (Stack, error) { return stackref.ParseKey(key) }

// IsLaneKey reports whether key names a lane (stackref.IsLaneKey).
func IsLaneKey(key string) bool { return stackref.IsLaneKey(key) }

// ParseStackRef reads the stack a tip or manifest ref names
// (stackref.ParseRef).
func ParseStackRef(ref string) (Stack, stackref.RefKind, bool, error) {
	return stackref.ParseRef(ref)
}

// LaneOwnerOfRef reports the lane owner's ULID when ref is in either lane
// namespace (stackref.LaneOwnerOfRef).
func LaneOwnerOfRef(ref string) (string, bool) { return stackref.LaneOwnerOfRef(ref) }

// ManifestBranch is the branch a stack's manifest names (its branch
// field): the key itself for an owner branch, the plain branch for a lane,
// whose lane is in the manifest's ref, never its grammar.
func ManifestBranch(key string) string {
	if s, err := ParseStackKey(key); err == nil {
		return s.Branch
	}
	return key
}

// StackTipRef is the ref holding a stack key's tip: refs/heads/<key> for
// an owner branch, refs/lanes/<ulid>/<branch> for a lane. Only a lane key
// is validated; an owner branch maps to refs/heads/<key> exactly as
// before lanes, so a caller keeps whatever check it already ran on the
// name (and a branch imported from GitHub with a name outside
// ValidBranchName stays reachable). A malformed lane key also falls back
// to refs/heads/<key>: pre-receive refuses an "@"-leading branch name, so
// no push creates that ref, and it reads as absent.
func StackTipRef(key string) string {
	if IsLaneKey(key) {
		if s, err := ParseStackKey(key); err == nil {
			return s.TipRef()
		}
	}
	return stackref.BranchRefPrefix + key
}
