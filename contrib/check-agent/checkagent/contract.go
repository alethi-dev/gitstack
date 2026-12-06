// Package checkagent is a reference check agent for GitStack's webhook
// builder: it takes check requests, reviews each change with Claude using a
// prompt from the repo, and reports the result through the checks API
// (docs/design/2026-12-05-policy-star-checks.md, Request and result).
//
// It imports nothing from the GitStack server, so it can be copied out and
// changed freely; the contract it speaks is written out in this file.
package checkagent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Delivery events.
const (
	EventChecks = "checks"
	EventCancel = "cancel"
	// EventTest is the delivery an owner sends from the Builders page to
	// check the URL and secret. It asks for nothing.
	EventTest = "test"
)

// Target kinds.
const (
	TargetBatch  = "batch"
	TargetReview = "review"
	TargetPush   = "push"
)

// Delivery is the body of a check request, and of its cancel (the same
// envelope with event "cancel" and its own delivery id).
type Delivery struct {
	// Delivery is this send's id, the same on every retry.
	Delivery string `json:"delivery"`
	// Request is the request's id, the same on its cancel. Every result
	// names it.
	Request  string      `json:"request"`
	Event    string      `json:"event"`
	Repo     string      `json:"repo"`
	Target   Target      `json:"target"`
	Checks   []CheckSpec `json:"checks"`
	CloneURL string      `json:"clone_url"`
	// Deadline is when a listed check that has not reported becomes an
	// error (RFC 3339); a report after it answers nothing.
	Deadline string `json:"deadline"`
}

// Target is what a request asks about.
type Target struct {
	Kind string `json:"kind"`
	// Review and Base are a review target's review and the commit its
	// range starts from (base..sha).
	Review string `json:"review,omitempty"`
	Base   string `json:"base,omitempty"`
	SHA    string `json:"sha"`
	Stack  string `json:"stack,omitempty"`
	// Ref and Before are a push target's ref and old commit.
	Ref    string `json:"ref,omitempty"`
	Before string `json:"before,omitempty"`
}

// CheckSpec is one check a request lists, with the labels it may report.
type CheckSpec struct {
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

// Outcomes a result may carry.
const (
	OutcomeRunning   = "running"
	OutcomePass      = "pass"
	OutcomeFail      = "fail"
	OutcomeSkipped   = "skipped"
	OutcomeCancelled = "cancelled"
	// OutcomeError says the builder broke; it needs request.
	OutcomeError = "error"
)

// Result is one check's report to the checks API:
// POST /api/v1/repos/{ns}/{name}/commits/{sha}/checks, with the builder's
// token. Posting again with the same external_id updates it.
type Result struct {
	Request    string    `json:"request"`
	Name       string    `json:"name"`
	Outcome    string    `json:"outcome"`
	Labels     []string  `json:"labels,omitempty"`
	Findings   []Finding `json:"findings,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	URL        string    `json:"url,omitempty"`
	ExternalID string    `json:"external_id,omitempty"`
}

// Finding is one thing a check found.
type Finding struct {
	// Key stays the same while the flagged code does: a dismissal applies
	// to it for as long as the review is open.
	Key      string `json:"key"`
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
}

// The contract's limits on a result (Timeouts and limits).
const (
	MaxFindings     = 100
	MaxMessageBytes = 300
	MaxDetailBytes  = 4 << 10
	MaxKeyBytes     = 200
	MaxPathBytes    = 1000
	MaxLabels       = 20
	MaxLabelBytes   = 40
	// MaxSummaryRunes is the checks API's cap on a summary, in characters.
	MaxSummaryRunes = 300
	MaxExternalID   = 200
	// MaxUpdates is how many times one result may be posted.
	MaxUpdates = 20
)

// SignatureHeader carries t=<unix>,v1=<hex HMAC-SHA256 of "<t>.<body>">,
// keyed with the builder's signing secret.
const SignatureHeader = "X-GitStack-Signature"

// SignatureTolerance is how far a signature's stamp may be from now.
const SignatureTolerance = 5 * time.Minute

// Sign is the signature header of body under secret at ts.
func Sign(body []byte, secret string, ts time.Time) string {
	stamp := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	return "t=" + stamp + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify reports whether header signs body with secret, stamped within
// SignatureTolerance of now. It compares in constant time.
func Verify(header string, body []byte, secret string, now time.Time) bool {
	if secret == "" {
		return false
	}
	var stamp string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if v, ok := strings.CutPrefix(part, "t="); ok {
			stamp = v
		} else if v, ok := strings.CutPrefix(part, "v1="); ok {
			sigs = append(sigs, v)
		}
	}
	sec, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || len(sigs) == 0 {
		return false
	}
	if d := now.Sub(time.Unix(sec, 0)); d > SignatureTolerance || d < -SignatureTolerance {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, s := range sigs {
		got, err := hex.DecodeString(s)
		if err == nil && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}
