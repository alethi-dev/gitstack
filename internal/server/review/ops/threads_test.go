package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestApplyThreadResolvedAccepts(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"2026-05-10T12:00:00Z","thread_id":%q}`,
		cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID))
	out, err := ApplyThreadResolvedOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	var probe struct {
		Op       string `json:"op"`
		ThreadID string `json:"thread_id"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Op != "thread_resolved" || probe.ThreadID != cmtTestCommentID {
		t.Errorf("got op=%q thread_id=%q", probe.Op, probe.ThreadID)
	}
}

func TestApplyThreadResolvedRejectsExtraFields(t *testing.T) {
	cases := []string{
		fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"x","thread_id":%q,"body":"forbidden"}`, cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID),
		fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"x","thread_id":%q,"anchor":{"kind":"change"}}`, cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID),
		fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"x","thread_id":%q,"parent_id":%q}`, cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID, cmtTestParentID),
		fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"x","thread_id":%q,"comment_id":%q}`, cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID, cmtTestParentID),
	}
	for i, c := range cases {
		_, err := ApplyThreadResolvedOverrides([]byte(c))
		if !errors.Is(err, ErrInvalidThreadOp) {
			t.Errorf("case %d err = %v; want ErrInvalidThreadOp", i, err)
		}
	}
}

func TestApplyThreadUnresolvedAccepts(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"thread_unresolved","op_id":%q,"author":%q,"created_at":"2026-05-10T12:00:00Z","thread_id":%q}`,
		cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID))
	out, err := ApplyThreadUnresolvedOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	var probe struct {
		Op       string `json:"op"`
		ThreadID string `json:"thread_id"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Op != "thread_unresolved" || probe.ThreadID != cmtTestCommentID {
		t.Errorf("got op=%q thread_id=%q", probe.Op, probe.ThreadID)
	}
}

func TestApplyThreadUnresolvedRejectsExtraFields(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"thread_unresolved","op_id":%q,"author":%q,"created_at":"x","thread_id":%q,"body":"forbidden"}`,
		cmtTestOpID, cmtTestAuthorULID, cmtTestCommentID))
	if _, err := ApplyThreadUnresolvedOverrides(raw); !errors.Is(err, ErrInvalidThreadOp) {
		t.Errorf("err = %v; want ErrInvalidThreadOp", err)
	}
}

func TestApplyThreadResolvedRejectsBadThreadID(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"x","thread_id":"bad"}`,
		cmtTestOpID, cmtTestAuthorULID))
	if _, err := ApplyThreadResolvedOverrides(raw); err == nil {
		t.Error("err = nil; want bad-thread-id rejection")
	}

	raw2 := []byte(fmt.Sprintf(`{"op":"thread_resolved","op_id":%q,"author":%q,"created_at":"x"}`,
		cmtTestOpID, cmtTestAuthorULID))
	if _, err := ApplyThreadResolvedOverrides(raw2); err == nil {
		t.Error("missing thread_id err = nil; want rejection")
	}
}
