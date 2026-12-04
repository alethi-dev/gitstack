package ops

import (
	"encoding/json"
	"testing"
)

const testAuthorULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

func TestEnvelopeMarshalsCanonicalKeys(t *testing.T) {
	e := Envelope{
		Op:         "comment_created",
		OpID:       "01HV0000000000000000000001",
		Author:     testAuthorULID,
		CreatedAt:  "2026-05-09T14:30:00Z",
		ClientKind: "human",
		ToolName:   "",
	}
	body, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"op", "op_id", "author", "created_at", "client_kind", "tool_name"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %q in %s", k, body)
		}
	}
}

func TestEnvelopeValidateRejectsMissingOp(t *testing.T) {
	e := Envelope{}
	if err := e.Validate(); err == nil {
		t.Errorf("validate accepted empty envelope")
	}
}

func TestEnvelopeValidateRejectsUnknownOpKind(t *testing.T) {
	e := Envelope{
		Op:        "thread_done",
		OpID:      "01HV0000000000000000000002",
		Author:    testAuthorULID,
		CreatedAt: "2026-05-17T14:30:00Z",
	}
	if err := e.Validate(); err == nil {
		t.Errorf("unknown op kind accepted")
	}
}

func TestEnvelopeValidateRejectsBadULID(t *testing.T) {
	e := Envelope{
		Op:        "comment_created",
		OpID:      "not-a-ulid",
		Author:    testAuthorULID,
		CreatedAt: "2026-05-09T14:30:00Z",
	}
	if err := e.Validate(); err == nil {
		t.Errorf("validate accepted bad op_id")
	}
}

func TestNormalizeToolName(t *testing.T) {
	cases := map[string]string{
		"Claude Code":   "claude-code",
		"Cursor IDE":    "cursor-ide",
		"devin/v2":      "devin-v2",
		"":              "",
		"   trim me   ": "trim-me",
	}
	for in, want := range cases {
		if got := NormalizeToolName(in); got != want {
			t.Errorf("NormalizeToolName(%q) = %q want %q", in, got, want)
		}
	}
}

func TestNormalizeToolNameTruncates(t *testing.T) {
	long := ""
	for i := 0; i < 100; i++ {
		long += "x"
	}
	got := NormalizeToolName(long)
	if len(got) > 64 {
		t.Errorf("len = %d; want ≤64", len(got))
	}
}

func TestEnvelopeAcceptsCommentEditedAndDeleted(t *testing.T) {
	for _, kind := range []string{"comment_edited", "comment_deleted"} {
		env := Envelope{
			Op:        kind,
			OpID:      "01HV0000000000000000000001",
			Author:    testAuthorULID,
			CreatedAt: "2026-05-09T12:00:00Z",
		}
		if err := env.Validate(); err != nil {
			t.Errorf("envelope kind=%s validate err = %v; want nil", kind, err)
		}
	}
}

func TestEnvelopeStillRejectsUnknownKinds(t *testing.T) {
	for _, kind := range []string{"garbage", "comment_resolved", "lgtm_pending"} {
		env := Envelope{
			Op:        kind,
			OpID:      "01HV0000000000000000000001",
			Author:    testAuthorULID,
			CreatedAt: "2026-05-09T12:00:00Z",
		}
		if err := env.Validate(); err == nil {
			t.Errorf("envelope kind=%s validate succeeded; want unknown op kind error", kind)
		}
	}
}

func TestAllowedOpKindsIncludesLGTM(t *testing.T) {
	for _, kind := range []string{"lgtm_given", "lgtm_withdrawn", "request_re_review"} {
		e := Envelope{
			Op:        kind,
			OpID:      "01HV0000000000000000000001",
			Author:    testAuthorULID,
			CreatedAt: "2026-05-10T12:00:00Z",
		}
		if err := e.Validate(); err != nil {
			t.Errorf("Envelope.Validate(%q) err = %v; want nil", kind, err)
		}
	}
}

func TestEnvelopeAcceptsThreadResolvedAndUnresolved(t *testing.T) {
	for _, kind := range []string{"thread_resolved", "thread_unresolved"} {
		env := Envelope{
			Op:        kind,
			OpID:      "01HV0000000000000000000001",
			Author:    testAuthorULID,
			CreatedAt: "2026-05-09T12:00:00Z",
		}
		if err := env.Validate(); err != nil {
			t.Errorf("envelope kind=%s validate err = %v; want nil", kind, err)
		}
	}
}
