// Package policyscript runs a repo's landing policy script,
// .gitstack/policy.star (docs/design/2026-12-03-policy-star.md). The
// script is Starlark and defines review(r): given what a review changes
// and who wrote it, it returns what the review needs before it can land.
//
// The package is pure: it reads no repo, runs no git and knows nothing of
// users or LGTMs. The git side builds the Change, app code fills in the
// rest of the Input, and the approval judge counts LGTMs and checks
// against the Requirements a run returns.
package policyscript

import (
	"strconv"
	"strings"
)

// Path is where a repo keeps its policy script, relative to the repo root.
// Error positions are reported against it.
const Path = ".gitstack/policy.star"

// MaxDiffBytes caps the diff of one review's slice that f.diff() can
// read: the lines of every file's Diff together, one byte per line
// separator included.
const MaxDiffBytes = 1 << 20

// File statuses.
const (
	StatusAdded    = "added"
	StatusModified = "modified"
	StatusDeleted  = "deleted"
	StatusRenamed  = "renamed"
)

// File is one changed file.
type File struct {
	Path string `json:"path"`
	// OldPath is the path before a rename, "" otherwise.
	OldPath string `json:"old_path,omitempty"`
	// Status is StatusAdded, StatusModified, StatusDeleted or
	// StatusRenamed.
	Status string `json:"status"`
	// Added and Removed count lines, 0 for a binary file.
	Added   int `json:"added"`
	Removed int `json:"removed"`
	// Size is the file's size in bytes at the tip, 0 when deleted.
	Size   int64 `json:"size"`
	Binary bool  `json:"binary,omitempty"`
}

// Diff is one file's added and removed lines, without the leading "+" or
// "-".
type Diff struct {
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// Commit is one commit of the review's latest patchset.
type Commit struct {
	SHA         string `json:"sha"`
	Subject     string `json:"subject"`
	Message     string `json:"message"`
	AuthorEmail string `json:"author_email"`
	// Trailers maps a trailer key to its values, in message order.
	Trailers map[string][]string `json:"trailers,omitempty"`
}

// Author is an account that wrote the review.
type Author struct {
	// Handle is "" for an unknown account.
	Handle string `json:"handle"`
	// Agent: the account pushed one of the review's patchsets with an
	// agent token.
	Agent bool `json:"agent,omitempty"`
}

// Change is the git-derived part of the Input, built by the git side for
// one patchset.
type Change struct {
	// Files is the review's own slice: its latest patchset against its
	// base.
	Files []File `json:"files,omitempty"`
	// StackFiles is everything from the base branch to the review's tip.
	StackFiles []File `json:"stack_files,omitempty"`
	// Commits are the latest patchset's commits, oldest first.
	Commits []Commit `json:"commits,omitempty"`
	// Diffs holds the diff of each entry of Files by its Path. A file with
	// no entry (a binary file, say) has an empty diff.
	Diffs map[string]Diff `json:"diffs,omitempty"`
	// DiffOverCap: the slice's diff is over MaxDiffBytes, so Diffs is not
	// filled and f.diff() is an error.
	DiffOverCap bool `json:"diff_over_cap,omitempty"`
	// Key is the change's identity, set by the builder from what fixes
	// every other field (the repository and the commits of the range and
	// the stack base): two changes with one Key are equal. Run keys its
	// result on it in place of the change's content, so a memoized result
	// is found without hashing the diffs, and a caller holding the change
	// without its Diffs can look one up (Cached). The script never sees
	// it. "" keys the result on the content.
	Key string `json:"-"`
}

// Input is everything review(r) sees.
type Input struct {
	// ID is the review's id, "R12".
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Base is the branch the review lands into, Branch its own branch
	// ("@alice/fix" for a lane).
	Base   string `json:"base"`
	Branch string `json:"branch"`
	// IsLane: the review is in a contributor's lane.
	IsLane bool `json:"is_lane,omitempty"`
	// Agent: some patchset of the review was pushed with an agent token.
	Agent  bool   `json:"agent,omitempty"`
	Author Author `json:"author"`
	// Authors are every account the review counts as its author
	// (ReviewAuthors in internal/server/review/policy).
	Authors []Author `json:"authors,omitempty"`
	Change
}

// Kind is what a Requirement asks for.
type Kind string

// Requirement kinds, one per builtin.
const (
	KindLGTMs     Kind = "lgtms"
	KindReviewers Kind = "reviewers"
	KindAnyOf     Kind = "any_of"
	KindAllOf     Kind = "all_of"
	KindCheck     Kind = "check"
	KindSigned    Kind = "signed"
	KindBlock     Kind = "block"
	KindWarn      Kind = "warn"
)

// Built-in group names, Group.Builtin.
const (
	GroupOwners  = "owners"
	GroupWriters = "writers"
	GroupHumans  = "humans"
	GroupAgents  = "agents"
)

// Group is who an lgtms requirement counts LGTMs from: a built-in group
// or the handles of a group() in the script.
type Group struct {
	// Builtin is GroupOwners, GroupWriters, GroupHumans or GroupAgents,
	// "" for a custom group.
	Builtin string `json:"builtin,omitempty"`
	// Name is a custom group's name= label, "" when it has none.
	Name    string   `json:"name,omitempty"`
	Handles []string `json:"handles,omitempty"`
}

// Label is how messages name the group: the built-in group's name, else
// the custom group's name, else its handles.
func (g Group) Label() string {
	switch {
	case g.Builtin != "":
		return g.Builtin
	case g.Name != "":
		return g.Name
	}
	return strings.Join(g.Handles, ", ")
}

// String renders the group as the script would write it.
func (g Group) String() string {
	if g.Builtin != "" {
		return strings.ToUpper(g.Builtin)
	}
	args := make([]string, 0, len(g.Handles)+1)
	for _, h := range g.Handles {
		args = append(args, strconv.Quote(h))
	}
	if g.Name != "" {
		args = append(args, "name = "+strconv.Quote(g.Name))
	}
	return "group(" + strings.Join(args, ", ") + ")"
}

// Requirement is one thing a review needs before it can land.
type Requirement struct {
	Kind Kind `json:"kind"`
	// N is lgtms' count.
	N int `json:"n,omitempty"`
	// By is lgtms' groups; a reviewer must be in all of them. The default
	// is WRITERS alone.
	By []Group `json:"by,omitempty"`
	// Reason is the reason= argument.
	Reason string `json:"reason,omitempty"`
	// Name is check's check name, or signed's file path.
	Name string `json:"name,omitempty"`
	// Message is block's or warn's message: the problem in a few words.
	Message string `json:"message,omitempty"`
	// Path is block's or warn's path=, the file the message is about.
	Path string `json:"path,omitempty"`
	// Detail is block's or warn's detail=, the rest of what it says.
	Detail string `json:"detail,omitempty"`
	// Children are any_of's or all_of's nested requirements.
	Children []Requirement `json:"children,omitempty"`
}

// Label is the requirement's label in messages: its reason, else the
// labels of its groups other than WRITERS, which every LGTM rule already
// means. "" when there is neither.
func (r Requirement) Label() string {
	if r.Reason != "" {
		return r.Reason
	}
	var names []string
	for _, g := range r.By {
		if g.Builtin == GroupWriters {
			continue
		}
		names = append(names, g.Label())
	}
	return strings.Join(names, ", ")
}

// String renders the requirement as the script would write it, defaults
// left out.
func (r Requirement) String() string {
	var args []string
	switch r.Kind {
	case KindLGTMs:
		args = append(args, strconv.Itoa(r.N))
		switch {
		case len(r.By) == 1 && r.By[0].Builtin == GroupWriters:
		case len(r.By) == 1:
			args = append(args, "by = "+r.By[0].String())
		case len(r.By) > 1:
			gs := make([]string, len(r.By))
			for i, g := range r.By {
				gs[i] = g.String()
			}
			args = append(args, "by = ["+strings.Join(gs, ", ")+"]")
		}
	case KindAnyOf, KindAllOf:
		for _, c := range r.Children {
			args = append(args, c.String())
		}
	case KindCheck, KindSigned:
		args = append(args, strconv.Quote(r.Name))
	case KindBlock, KindWarn:
		args = append(args, strconv.Quote(r.Message))
		if r.Path != "" {
			args = append(args, "path = "+strconv.Quote(r.Path))
		}
		if r.Detail != "" {
			args = append(args, "detail = "+strconv.Quote(r.Detail))
		}
	}
	if r.Reason != "" {
		args = append(args, "reason = "+strconv.Quote(r.Reason))
	}
	return string(r.Kind) + "(" + strings.Join(args, ", ") + ")"
}

// Result is what one run of review(r) returned.
type Result struct {
	// Requirements is review(r)'s return value, in order; empty for None.
	Requirements []Requirement `json:"requirements,omitempty"`
	// Prints is what the script printed, top-level code first.
	Prints []string `json:"prints,omitempty"`
}

// clone copies r deeply, so a memoized Result can't be changed through a
// copy handed out.
func (r Result) clone() Result {
	out := Result{Prints: append([]string(nil), r.Prints...)}
	out.Requirements = cloneReqs(r.Requirements)
	return out
}

// cloneReqs copies rs deeply; an empty list is nil, as it comes back
// from a child process (Subprocess), so both evaluators agree.
func cloneReqs(rs []Requirement) []Requirement {
	if len(rs) == 0 {
		return nil
	}
	out := make([]Requirement, len(rs))
	for i, r := range rs {
		out[i] = r
		out[i].By = nil
		if len(r.By) > 0 {
			out[i].By = make([]Group, len(r.By))
			for j, g := range r.By {
				out[i].By[j] = g
				out[i].By[j].Handles = append([]string(nil), g.Handles...)
			}
		}
		out[i].Children = cloneReqs(r.Children)
	}
	return out
}

// Error is a policy script failure: a syntax error, a runtime error, an
// exhausted step budget, a canceled run or a bad return value. Every
// error Compile, Program.Run and Run return is an *Error.
type Error struct {
	// Pos is "line:col" in Path, "" when the failure has no place in the
	// file.
	Pos string
	Msg string
	// Line is the text of the line Pos names, "" when there is none.
	Line string
	// err is the context's error when the run was canceled.
	err error
}

func (e *Error) Error() string {
	if e.Pos == "" {
		return Path + ": " + e.Msg
	}
	return Path + ":" + e.Pos + ": " + e.Msg
}

// Unwrap returns the context's error when the run was canceled, so
// errors.Is(err, context.Canceled) tells a canceled run from a broken
// script.
func (e *Error) Unwrap() error { return e.err }

// Size estimates the bytes c holds, for a cache's bound.
func (c Change) Size() int {
	n := len(c.Key)
	for _, fs := range [][]File{c.Files, c.StackFiles} {
		for _, f := range fs {
			n += 64 + len(f.Path) + len(f.OldPath)
		}
	}
	for _, cm := range c.Commits {
		n += 64 + len(cm.SHA) + len(cm.Subject) + len(cm.Message) + len(cm.AuthorEmail)
		for k, vs := range cm.Trailers {
			n += len(k)
			for _, v := range vs {
				n += 16 + len(v)
			}
		}
	}
	for k, d := range c.Diffs {
		n += len(k)
		for _, l := range d.Added {
			n += 16 + len(l)
		}
		for _, l := range d.Removed {
			n += 16 + len(l)
		}
	}
	return n
}
