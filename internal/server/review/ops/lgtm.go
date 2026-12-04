package ops

import (
	"encoding/json"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// ApplyLGTMGivenOverrides validates a lgtm_given op: patchset (positive int,
// required); no body, anchor, parent_id, comment_id, thread_id, addressee,
// or message. The patchset is informational only; the validator does not
// check it exists — that's a handler concern.
func ApplyLGTMGivenOverrides(raw []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse lgtm_given: %w", err)
	}
	for _, k := range []string{"body", "anchor", "parent_id", "comment_id", "thread_id", "addressee", "message"} {
		if _, ok := m[k]; ok {
			return nil, fmt.Errorf("%w: lgtm_given must not include %s", ErrInvalidLGTMOp, k)
		}
	}
	r, ok := m["patchset"]
	if !ok || len(r) == 0 || string(r) == "null" {
		return nil, fmt.Errorf("%w: patchset is required", ErrInvalidLGTMOp)
	}
	var patchset int
	if err := json.Unmarshal(r, &patchset); err != nil {
		return nil, fmt.Errorf("%w: invalid patchset encoding: %v", ErrInvalidLGTMOp, err)
	}
	if patchset <= 0 {
		return nil, fmt.Errorf("%w: patchset %d not positive", ErrInvalidLGTMOp, patchset)
	}
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, fmt.Errorf("marshal lgtm_given: %w", err)
	}
	return out, nil
}

// ApplyRequestReReviewOverrides validates a request_re_review op: addressee
// (ULID, required); message (string, optional, ≤ MaxBodyBytes). Permission +
// addressee-active-LGTM check live at the handler.
func ApplyRequestReReviewOverrides(raw []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse request_re_review: %w", err)
	}
	for _, k := range []string{"patchset", "body", "anchor", "parent_id", "comment_id", "thread_id"} {
		if _, ok := m[k]; ok {
			return nil, fmt.Errorf("%w: request_re_review must not include %s", ErrInvalidLGTMOp, k)
		}
	}
	var addressee string
	hasAddressee := false
	if r, ok := m["addressee"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &addressee); err != nil {
			return nil, fmt.Errorf("%w: invalid addressee encoding: %v", ErrInvalidLGTMOp, err)
		}
		hasAddressee = true
	}
	// A request_re_review may broadcast (no addressee). When an addressee is
	// present, it must be a valid ULID.
	if hasAddressee && addressee != "" && !ulid.Valid(addressee) {
		return nil, fmt.Errorf("%w: invalid addressee %q", ErrInvalidLGTMOp, addressee)
	}
	if hasAddressee && addressee == "" {
		delete(m, "addressee")
	}
	if r, ok := m["message"]; ok && len(r) > 0 && string(r) != "null" {
		var msg string
		if err := json.Unmarshal(r, &msg); err != nil {
			return nil, fmt.Errorf("%w: invalid message encoding: %v", ErrInvalidLGTMOp, err)
		}
		if len(msg) > MaxBodyBytes {
			return nil, fmt.Errorf("%w: %d bytes > %d", ErrBodyTooLarge, len(msg), MaxBodyBytes)
		}
	}
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, fmt.Errorf("marshal request_re_review: %w", err)
	}
	return out, nil
}

// ApplyLGTMWithdrawnOverrides validates a lgtm_withdrawn op: envelope only,
// no payload fields. The handler checks the actor's prior lgtm_given on the
// same ref.
func ApplyLGTMWithdrawnOverrides(raw []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse lgtm_withdrawn: %w", err)
	}
	for _, k := range []string{"patchset", "body", "anchor", "parent_id", "comment_id", "thread_id", "addressee", "message"} {
		if _, ok := m[k]; ok {
			return nil, fmt.Errorf("%w: lgtm_withdrawn must not include %s", ErrInvalidLGTMOp, k)
		}
	}
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, fmt.Errorf("marshal lgtm_withdrawn: %w", err)
	}
	return out, nil
}
