// Package ops owns the op envelope, the server-override write path, and
// op-uniqueness validation.
package ops

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Envelope is the common shape every op shares.
type Envelope struct {
	Op         string `json:"op"`
	OpID       string `json:"op_id"`
	Author     string `json:"author"`
	CreatedAt  string `json:"created_at"`
	ClientKind string `json:"client_kind"`
	ToolName   string `json:"tool_name"`
}

var allowedOpKinds = map[string]bool{
	"comment_created":   true,
	"comment_edited":    true,
	"comment_deleted":   true,
	"thread_resolved":   true,
	"thread_unresolved": true,
	"lgtm_given":        true,
	"lgtm_withdrawn":    true,
	"request_re_review": true,
}

func (e Envelope) Validate() error {
	if e.Op == "" {
		return errors.New("op is required")
	}
	if !allowedOpKinds[e.Op] {
		return fmt.Errorf("unknown op kind %q", e.Op)
	}
	if !ulid.Valid(e.OpID) {
		return fmt.Errorf("invalid op_id %q", e.OpID)
	}
	if !ulid.Valid(e.Author) {
		return fmt.Errorf("invalid author %q", e.Author)
	}
	if e.CreatedAt == "" {
		return errors.New("created_at is required")
	}
	return nil
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// NormalizeToolName lowercases, replaces non-alphanumeric runs with "-", trims
// leading/trailing "-", and truncates to 64 chars.
func NormalizeToolName(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = nonAlnum.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}
