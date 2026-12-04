package ops

import (
	"encoding/json"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// ApplyThreadResolvedOverrides validates a thread_resolved op: thread_id (ULID,
// required), no body, no anchor, no parent_id, no comment_id. The actor's
// permission to resolve (thread author OR change author) is checked at the
// handler layer; this validator is shape-only.
func ApplyThreadResolvedOverrides(raw []byte) ([]byte, error) {
	return applyThreadKindOverrides(raw, "thread_resolved")
}

// ApplyThreadUnresolvedOverrides validates a thread_unresolved op. Same shape
// as thread_resolved.
func ApplyThreadUnresolvedOverrides(raw []byte) ([]byte, error) {
	return applyThreadKindOverrides(raw, "thread_unresolved")
}

func applyThreadKindOverrides(raw []byte, kind string) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", kind, err)
	}
	for _, k := range []string{"body", "anchor", "parent_id", "comment_id"} {
		if _, ok := m[k]; ok {
			return nil, fmt.Errorf("%w: %s must not include %s", ErrInvalidThreadOp, kind, k)
		}
	}
	var threadID string
	if r, ok := m["thread_id"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &threadID); err != nil {
			return nil, fmt.Errorf("invalid thread_id encoding: %w", err)
		}
	}
	if !ulid.Valid(threadID) {
		return nil, fmt.Errorf("%w: invalid thread_id %q", ErrInvalidThreadOp, threadID)
	}
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", kind, err)
	}
	return out, nil
}
