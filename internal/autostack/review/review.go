// Package review is the AI code-reviewer behind `gs autostack` Slice 2. It
// looks at one stack entry (its diff + intent, plus any build failure) and
// returns findings, each tagged auto-fix (with a patch to apply) or flag
// (recorded for the human). It mirrors internal/autostack/decompose's proposer.
package review

import "context"

// FindingKind is whether a finding is applied automatically or recorded for the human.
type FindingKind int

const (
	// Flag: the reviewer is unsure; recorded as a review comment (Slice 3), code untouched.
	Flag FindingKind = iota
	// AutoFix: the reviewer is confident; Patch is applied and blended into the owning entry.
	AutoFix
)

func (k FindingKind) String() string {
	if k == AutoFix {
		return "autofix"
	}
	return "flag"
}

// EntryContext is everything the reviewer needs to review one stack entry.
type EntryContext struct {
	Index       int    // 0-based position in the stack
	Title       string // the entry's title / commit subject
	Intent      string // the overall change intent
	Diff        string // unified diff of this entry alone (base_i..tip_i)
	BuildOutput string // compiler output, non-empty only when this entry failed to build
}

// Finding is one issue the reviewer raises about an entry.
type Finding struct {
	Entry    int         // stack index this finding is attributed to (set by the caller)
	File     string      // file the finding concerns
	Line     int         // line within File (0 if N/A)
	Category string      // "bug" | "security" | "intent" | "docs" | "build" | "format"
	Kind     FindingKind // AutoFix or Flag
	Message  string      // human-readable description
	Patch    string      // unified diff; set when Kind == AutoFix
}

// Reviewer turns one entry into a set of findings.
type Reviewer interface {
	Review(ctx context.Context, ec EntryContext) ([]Finding, error)
}

// StubReviewer returns canned findings for tests, and is run.go's no-findings
// reviewer. Func may be nil (returns no findings). The caller sets
// Finding.Entry, so Func need not.
type StubReviewer struct {
	Func func(ec EntryContext) []Finding
}

func (s StubReviewer) Review(_ context.Context, ec EntryContext) ([]Finding, error) {
	if s.Func == nil {
		return nil, nil
	}
	return s.Func(ec), nil
}
