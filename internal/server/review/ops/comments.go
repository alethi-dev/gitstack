package ops

import (
	"encoding/json"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/ulid"
)

// ApplyCommentCreatedOverrides parses a server-overridden comment_created op
// (envelope already applied), validates kind-specific fields, mints comment_id
// if absent, and returns the re-marshaled bytes plus the (possibly minted)
// comment_id. parent_id is accepted for threaded replies: it must be a valid
// ULID and must not equal comment_id (no self-parenting).
func ApplyCommentCreatedOverrides(raw []byte) ([]byte, string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("parse comment_created: %w", err)
	}

	var parentID string
	if r, ok := m["parent_id"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &parentID); err != nil {
			return nil, "", fmt.Errorf("invalid parent_id encoding: %w", err)
		}
		if !ulid.Valid(parentID) {
			return nil, "", fmt.Errorf("%w: invalid parent_id %q", ErrInvalidCommentOp, parentID)
		}
	}

	var cmtID string
	if r, ok := m["comment_id"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &cmtID); err != nil {
			return nil, "", fmt.Errorf("invalid comment_id encoding: %w", err)
		}
		if !ulid.Valid(cmtID) {
			return nil, "", fmt.Errorf("invalid comment_id %q", cmtID)
		}
	} else {
		gen, err := ulid.New()
		if err != nil {
			return nil, "", fmt.Errorf("generate comment_id: %w", err)
		}
		cmtID = gen
	}
	if parentID != "" && parentID == cmtID {
		return nil, "", fmt.Errorf("%w: parent_id cannot equal comment_id", ErrInvalidCommentOp)
	}

	var body string
	if err := json.Unmarshal(m["body"], &body); err != nil {
		return nil, "", fmt.Errorf("invalid body encoding: %w", err)
	}
	if body == "" {
		return nil, "", fmt.Errorf("%w: body is required", ErrInvalidCommentOp)
	}
	if len(body) > MaxBodyBytes {
		return nil, "", fmt.Errorf("%w: %d bytes > %d", ErrBodyTooLarge, len(body), MaxBodyBytes)
	}

	var anchor Anchor
	if err := json.Unmarshal(m["anchor"], &anchor); err != nil {
		return nil, "", fmt.Errorf("invalid anchor encoding: %w", err)
	}
	if err := anchor.Validate(); err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalidAnchor, err)
	}

	cmtIDBytes, _ := json.Marshal(cmtID)
	m["comment_id"] = cmtIDBytes
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, "", fmt.Errorf("marshal comment_created: %w", err)
	}
	return out, cmtID, nil
}

// ApplyCommentEditedOverrides validates a comment_edited op's kind-specific
// shape: comment_id (ULID, required) and body (non-empty, ≤MaxBodyBytes).
// Edits MUST NOT carry anchor or parent_id.
//
// Author-equals-original-author enforcement is the handler's responsibility
// (it requires reading the user's ref to find the targeted comment).
func ApplyCommentEditedOverrides(raw []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse comment_edited: %w", err)
	}
	if _, ok := m["anchor"]; ok {
		return nil, fmt.Errorf("%w: comment_edited must not include anchor", ErrInvalidCommentOp)
	}
	if _, ok := m["parent_id"]; ok {
		return nil, fmt.Errorf("%w: comment_edited must not include parent_id", ErrInvalidCommentOp)
	}
	var cmtID string
	if r, ok := m["comment_id"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &cmtID); err != nil {
			return nil, fmt.Errorf("invalid comment_id encoding: %w", err)
		}
	}
	if !ulid.Valid(cmtID) {
		return nil, fmt.Errorf("invalid comment_id %q", cmtID)
	}
	var body string
	if err := json.Unmarshal(m["body"], &body); err != nil {
		return nil, fmt.Errorf("invalid body encoding: %w", err)
	}
	if body == "" {
		return nil, fmt.Errorf("%w: body is required", ErrInvalidCommentOp)
	}
	if len(body) > MaxBodyBytes {
		return nil, fmt.Errorf("%w: %d bytes > %d", ErrBodyTooLarge, len(body), MaxBodyBytes)
	}
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, fmt.Errorf("marshal comment_edited: %w", err)
	}
	return out, nil
}

// ApplyCommentDeletedOverrides validates a comment_deleted op: comment_id
// (ULID, required), no body, no anchor, no parent_id. Tombstone semantics —
// the original body is preserved in the ref chain forever; the projection
// layer just hides the comment.
func ApplyCommentDeletedOverrides(raw []byte) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse comment_deleted: %w", err)
	}
	for _, k := range []string{"body", "anchor", "parent_id"} {
		if _, ok := m[k]; ok {
			return nil, fmt.Errorf("%w: comment_deleted must not include %s", ErrInvalidCommentOp, k)
		}
	}
	var cmtID string
	if r, ok := m["comment_id"]; ok && len(r) > 0 && string(r) != "null" {
		if err := json.Unmarshal(r, &cmtID); err != nil {
			return nil, fmt.Errorf("invalid comment_id encoding: %w", err)
		}
	}
	if !ulid.Valid(cmtID) {
		return nil, fmt.Errorf("invalid comment_id %q", cmtID)
	}
	out, err := marshalSortedMap(m)
	if err != nil {
		return nil, fmt.Errorf("marshal comment_deleted: %w", err)
	}
	return out, nil
}
