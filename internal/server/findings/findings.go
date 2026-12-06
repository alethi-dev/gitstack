// Package findings keeps the dismissals of the findings builders report
// on reviews (docs/design/2026-12-05-policy-star-checks.md, decision 13
// and Findings), and turns a check request's result into what review(r)
// reads as r.checks[name] (policyscript.CheckResult).
//
// A dismissal is keyed by (repo, review, builder, check, finding key) and
// records who dismissed it, whether with an agent token, why, on which
// patchset and when, and a fingerprint of the flagged line (Fingerprint:
// its path and its text at that patchset's tip). It applies while the
// review is open and the flagged line's text is unchanged: a push that
// changes the code on the line opens the finding again, even when the
// builder keeps its key.
package findings

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/db"
)

// MaxReason caps a dismissal's reason, in bytes.
const MaxReason = 300

// What a dismissal says the finding is (Dismissal.As): the preset the
// dismisser picks; the reason is optional text beside it.
const (
	FalsePositive  = "false_positive"
	AcceptedRisk   = "accepted_risk"
	FixedElsewhere = "fixed_elsewhere"
)

// ValidAs reports whether as is a dismissal preset.
func ValidAs(as string) bool {
	return as == FalsePositive || as == AcceptedRisk || as == FixedElsewhere
}

// ErrNoPreset: a dismissal names its preset.
var ErrNoPreset = errors.New("findings: a dismissal is a false_positive, an accepted_risk or fixed_elsewhere")

// Key names one finding of one builder's check on one review.
type Key struct {
	RepoID   string
	ReviewID string
	// IntegrationID is the builder's id.
	IntegrationID string
	Check         string
	Finding       string
}

// Dismissal is a finding someone dismissed.
type Dismissal struct {
	Key
	// By is the ULID of whoever dismissed it.
	By string
	// Agent: they dismissed it with an agent token.
	Agent bool
	// As is the dismissal's preset (FalsePositive, AcceptedRisk or
	// FixedElsewhere).
	As string
	// Reason is optional text beside it.
	Reason   string
	Patchset int
	// LineFingerprint is Fingerprint of the flagged line when it was
	// dismissed; "" for a finding with no line, whose dismissal applies
	// whatever the code.
	LineFingerprint string
	At              time.Time
}

// Fingerprint is the fingerprint of the line at path whose text is
// lineText, without its line ending.
func Fingerprint(path, lineText string) string {
	sum := sha256.Sum256([]byte(path + "\x00" + strings.TrimRight(lineText, "\r\n")))
	return hex.EncodeToString(sum[:])
}

// LineReader answers the current text of line (1-based) of the file at
// path, false when there is no such line (or the caller cannot read it).
// It reads the commit the findings are judged at: the review's tip.
type LineReader func(path string, line int) (string, bool)

// Applies reports whether d still applies to finding f: it has no line
// fingerprint, or the text of f's line that lines reads has the same one.
// With no reader (nil), a dismissal of a line never applies: nothing says
// the code is unchanged.
func (d Dismissal) Applies(f checks.Finding, lines LineReader) bool {
	if d.LineFingerprint == "" {
		return true
	}
	if lines == nil || f.Path == "" || f.Line <= 0 {
		return false
	}
	text, ok := lines(f.Path, f.Line)
	return ok && Fingerprint(f.Path, text) == d.LineFingerprint
}

// Store keeps dismissals.
type Store struct {
	q, qw *db.Queries
	now   func() time.Time
}

// NewStore is a Store reading through readDB and writing through writeDB.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB), now: time.Now}
}

// WithClock makes the store stamp dismissals with now; for tests.
func (s *Store) WithClock(now func() time.Time) *Store {
	s.now = now
	return s
}

// Dismiss records d with its preset (ErrNoPreset without a valid one),
// its optional reason cleaned like a script's text and capped at
// MaxReason bytes; At is now. A second dismissal of the same key replaces
// the first.
func (s *Store) Dismiss(ctx context.Context, d Dismissal) (Dismissal, error) {
	d.Reason = strings.TrimSpace(policyscript.TextBytes(strings.TrimSpace(d.Reason), MaxReason))
	if !ValidAs(d.As) {
		return d, ErrNoPreset
	}
	if d.RepoID == "" || d.ReviewID == "" || d.IntegrationID == "" || d.Check == "" || d.Finding == "" || d.By == "" {
		return d, errors.New("findings: a dismissal needs a repo, review, builder, check, key and author")
	}
	d.At = s.now().UTC()
	return d, s.qw.UpsertFindingDismissal(ctx, db.UpsertFindingDismissalParams{
		RepoID: d.RepoID, ReviewID: d.ReviewID, IntegrationID: d.IntegrationID, CheckName: d.Check, FindingKey: d.Finding,
		DismissedBy: d.By, Agent: d.Agent, Reason: d.Reason, DismissedAs: d.As, Patchset: int64(d.Patchset), LineFingerprint: d.LineFingerprint,
		CreatedAt: checks.Stamp(d.At),
	})
}

// Undismiss removes k's dismissal; false when there was none.
func (s *Store) Undismiss(ctx context.Context, k Key) (bool, error) {
	n, err := s.qw.DeleteFindingDismissal(ctx, db.DeleteFindingDismissalParams{RepoID: k.RepoID, ReviewID: k.ReviewID,
		IntegrationID: k.IntegrationID, CheckName: k.Check, FindingKey: k.Finding})
	return n > 0, err
}

// ForReview is every dismissal on review reviewID of repoID, by builder,
// check and key.
func (s *Store) ForReview(ctx context.Context, repoID, reviewID string) ([]Dismissal, error) {
	rows, err := s.q.ListReviewFindingDismissals(ctx, db.ListReviewFindingDismissalsParams{RepoID: repoID, ReviewID: reviewID})
	if err != nil {
		return nil, err
	}
	out := make([]Dismissal, 0, len(rows))
	for _, r := range rows {
		at, _ := time.Parse(time.RFC3339Nano, r.CreatedAt)
		out = append(out, Dismissal{Key: Key{RepoID: r.RepoID, ReviewID: r.ReviewID, IntegrationID: r.IntegrationID, Check: r.CheckName,
			Finding: r.FindingKey}, By: r.DismissedBy, Agent: r.Agent, As: r.DismissedAs, Reason: r.Reason, Patchset: int(r.Patchset),
			LineFingerprint: r.LineFingerprint, At: at})
	}
	return out, nil
}

// Index is a review's dismissals by builder, check and key.
type Index map[[3]string]Dismissal

// NewIndex indexes ds.
func NewIndex(ds []Dismissal) Index {
	idx := make(Index, len(ds))
	for _, d := range ds {
		idx[[3]string{d.IntegrationID, d.Check, d.Finding}] = d
	}
	return idx
}

// Of is the dismissal of finding key of builder integrationID's check.
func (idx Index) Of(integrationID, check, key string) (Dismissal, bool) {
	d, ok := idx[[3]string{integrationID, check, key}]
	return d, ok
}

// Fill is fs, the findings builder integrationID reported for check, as
// review(r) reads them: each one whose dismissal in idx still applies
// (Dismissal.Applies, reading the flagged line's current text through
// lines) with Dismissed, DismissedBy (handleOf of the dismisser's ULID,
// and whether with an agent token), DismissedAs and DismissedReason.
func Fill(fs []checks.Finding, idx Index, integrationID, check string, handleOf func(ulid string) string, lines LineReader) []policyscript.Finding {
	if len(fs) == 0 {
		return nil
	}
	out := make([]policyscript.Finding, 0, len(fs))
	for _, f := range fs {
		pf := policyscript.Finding{Key: f.Key, Severity: f.Severity, Path: f.Path, Line: f.Line, Message: f.Message, Detail: f.Detail}
		if d, ok := idx.Of(integrationID, check, f.Key); ok && d.Applies(f, lines) {
			handle := ""
			if handleOf != nil {
				handle = handleOf(d.By)
			}
			pf.Dismissed, pf.DismissedBy, pf.DismissedAs, pf.DismissedReason = true, &policyscript.Author{Handle: handle, Agent: d.Agent}, d.As, d.Reason
		}
		out = append(out, pf)
	}
	return out
}

// ScriptResult is check request r's result for check, as review(r) reads
// it in r.checks: res is the builder's newest report (found false when it
// has sent none), its findings filled from idx and lines (Fill). A
// cancelled request is
// cancelled; one not yet delivered or not yet reported on is requested,
// until its deadline makes it an error.
func ScriptResult(r cirequests.CheckRequest, check string, res checks.Result, found bool, idx Index, handleOf func(ulid string) string, lines LineReader) policyscript.CheckResult {
	switch {
	case r.Cancelled():
		return policyscript.CheckResult{State: policyscript.CheckCancelled}
	case !found && (!r.ExpiredAt.IsZero() || r.State == cirequests.StateFailed):
		// Past its deadline, or never taken: its send failed for good.
		return policyscript.CheckResult{State: policyscript.CheckError}
	case !found:
		return policyscript.CheckResult{State: policyscript.CheckRequested}
	}
	out := policyscript.CheckResult{Labels: res.Labels, Summary: res.Summary, URL: res.URL,
		Findings: Fill(res.Findings, idx, r.IntegrationID, check, handleOf, lines)}
	switch res.Outcome {
	case checks.OutcomeRunning, "":
		out.State = policyscript.CheckRunning
	case checks.OutcomeError:
		out.State = policyscript.CheckError
	case checks.OutcomeCancelled:
		out.State = policyscript.CheckCancelled
	default:
		out.State, out.Outcome = policyscript.CheckDone, string(res.Outcome)
	}
	if len(out.Labels) == 0 {
		out.Labels = nil
	}
	return out
}
