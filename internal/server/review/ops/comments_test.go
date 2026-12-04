package ops

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const cmtTestOpID = "01HV0000000000000000000001"
const cmtTestAuthorULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"
const cmtTestCommentID = "01HVCMTABCDEFGHJKMNPQRSTVZ"
const cmtTestParentID = "01HVPARNT00000000000000000"

func goodCreatedRaw(extra string) []byte {
	return []byte(`{
		"op":"comment_created","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"body":"hi","anchor":{"kind":"change"}` + extra + `
	}`)
}

func TestApplyCommentCreatedMintsCommentID(t *testing.T) {
	out, cmtID, err := ApplyCommentCreatedOverrides(goodCreatedRaw(""))
	if err != nil {
		t.Fatalf("ApplyCommentCreatedOverrides: %v", err)
	}
	if !ulidLikeLen(cmtID) {
		t.Errorf("comment_id len = %d; want 26", len(cmtID))
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	var got string
	json.Unmarshal(m["comment_id"], &got)
	if got != cmtID {
		t.Errorf("baked comment_id = %q; want %q", got, cmtID)
	}
}

func ulidLikeLen(s string) bool { return len(s) == 26 }

func TestApplyCommentCreatedAcceptsClientCommentID(t *testing.T) {
	raw := goodCreatedRaw(`,"comment_id":"` + cmtTestCommentID + `"`)
	_, got, err := ApplyCommentCreatedOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if got != cmtTestCommentID {
		t.Errorf("comment_id = %q; want %q", got, cmtTestCommentID)
	}
}

func TestApplyCommentCreatedRejectsBadCommentID(t *testing.T) {
	raw := goodCreatedRaw(`,"comment_id":"not-a-ulid"`)
	if _, _, err := ApplyCommentCreatedOverrides(raw); err == nil {
		t.Errorf("accepted invalid comment_id")
	}
}

func TestApplyCommentCreatedRejectsEmptyBody(t *testing.T) {
	raw := []byte(`{
		"op":"comment_created","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"body":"","anchor":{"kind":"change"}
	}`)
	if _, _, err := ApplyCommentCreatedOverrides(raw); err == nil {
		t.Errorf("accepted empty body")
	}
}

func TestApplyCommentCreatedRejectsOversizeBody(t *testing.T) {
	big := strings.Repeat("a", MaxBodyBytes+1)
	raw := []byte(`{
		"op":"comment_created","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"body":"` + big + `","anchor":{"kind":"change"}
	}`)
	_, _, err := ApplyCommentCreatedOverrides(raw)
	if err == nil || !strings.Contains(err.Error(), "body too large") {
		t.Errorf("err = %v; want body-too-large", err)
	}
}

func TestApplyCommentCreatedRejectsBadAnchor(t *testing.T) {
	raw := []byte(`{
		"op":"comment_created","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"body":"x","anchor":{"kind":"line","patchset":1,"file":"f.go","start_line":3,"end_line":2}
	}`)
	if _, _, err := ApplyCommentCreatedOverrides(raw); err == nil {
		t.Errorf("accepted bad anchor (end<start)")
	}
}

func TestApplyCommentCreatedAcceptsValidParentID(t *testing.T) {
	raw := goodCreatedRaw(`,"comment_id":"` + cmtTestCommentID + `","parent_id":"` + cmtTestParentID + `"`)
	out, cmtID, err := ApplyCommentCreatedOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	if cmtID != cmtTestCommentID {
		t.Errorf("cmtID = %q; want %q", cmtID, cmtTestCommentID)
	}
	var probe struct {
		ParentID string `json:"parent_id"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.ParentID != cmtTestParentID {
		t.Errorf("parent_id = %q; want %q", probe.ParentID, cmtTestParentID)
	}
}

func TestApplyCommentCreatedRejectsParentEqualsComment(t *testing.T) {
	raw := goodCreatedRaw(`,"comment_id":"` + cmtTestCommentID + `","parent_id":"` + cmtTestCommentID + `"`)
	_, _, err := ApplyCommentCreatedOverrides(raw)
	if !errors.Is(err, ErrInvalidCommentOp) {
		t.Errorf("err = %v; want ErrInvalidCommentOp", err)
	}
}

func TestApplyCommentCreatedRejectsBadParentULID(t *testing.T) {
	raw := goodCreatedRaw(`,"comment_id":"` + cmtTestCommentID + `","parent_id":"not-a-ulid"`)
	_, _, err := ApplyCommentCreatedOverrides(raw)
	if err == nil {
		t.Errorf("err = nil; want invalid parent_id")
	}
}

func TestApplyCommentCreatedAcceptsNullParentID(t *testing.T) {
	raw := goodCreatedRaw(`,"parent_id":null`)
	if _, _, err := ApplyCommentCreatedOverrides(raw); err != nil {
		t.Errorf("err = %v; want nil for explicit null parent_id", err)
	}
}

func TestApplyCommentEditedRequiresCommentIDAndBody(t *testing.T) {
	good := []byte(`{
		"op":"comment_edited","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"comment_id":"` + cmtTestCommentID + `","body":"new text"
	}`)
	out, err := ApplyCommentEditedOverrides(good)
	if err != nil {
		t.Errorf("good edit rejected: %v", err)
	}
	var m map[string]json.RawMessage
	json.Unmarshal(out, &m)
	if _, ok := m["body"]; !ok {
		t.Errorf("output missing body field")
	}
}

func TestApplyCommentEditedRejectsMissingCommentID(t *testing.T) {
	raw := []byte(`{
		"op":"comment_edited","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"body":"new text"
	}`)
	if _, err := ApplyCommentEditedOverrides(raw); err == nil {
		t.Errorf("accepted missing comment_id")
	}
}

func TestApplyCommentEditedRejectsBadCommentID(t *testing.T) {
	raw := []byte(`{
		"op":"comment_edited","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"comment_id":"nope","body":"x"
	}`)
	if _, err := ApplyCommentEditedOverrides(raw); err == nil {
		t.Errorf("accepted bad comment_id")
	}
}

func TestApplyCommentEditedRejectsEmptyBody(t *testing.T) {
	raw := []byte(`{
		"op":"comment_edited","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"comment_id":"` + cmtTestCommentID + `","body":""
	}`)
	if _, err := ApplyCommentEditedOverrides(raw); err == nil {
		t.Errorf("accepted empty body")
	}
}

func TestApplyCommentEditedRejectsAnchor(t *testing.T) {
	raw := []byte(`{
		"op":"comment_edited","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"comment_id":"` + cmtTestCommentID + `","body":"x",
		"anchor":{"kind":"change"}
	}`)
	if _, err := ApplyCommentEditedOverrides(raw); err == nil {
		t.Errorf("accepted edit with anchor")
	}
}

func TestApplyCommentDeletedRequiresOnlyCommentID(t *testing.T) {
	good := []byte(`{
		"op":"comment_deleted","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"comment_id":"` + cmtTestCommentID + `"
	}`)
	if _, err := ApplyCommentDeletedOverrides(good); err != nil {
		t.Errorf("good delete rejected: %v", err)
	}
}

func TestApplyCommentDeletedRejectsExtraFields(t *testing.T) {
	cases := map[string]string{
		"body":      `,"body":"x"`,
		"anchor":    `,"anchor":{"kind":"change"}`,
		"parent_id": `,"parent_id":"01HVPARENTCOMMENTID1234567"`,
	}
	for name, extra := range cases {
		raw := []byte(`{
			"op":"comment_deleted","op_id":"` + cmtTestOpID + `",
			"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
			"comment_id":"` + cmtTestCommentID + `"` + extra + `
		}`)
		if _, err := ApplyCommentDeletedOverrides(raw); err == nil {
			t.Errorf("accepted delete with extra %q", name)
		}
	}
}

func TestApplyCommentDeletedRejectsBadCommentID(t *testing.T) {
	raw := []byte(`{
		"op":"comment_deleted","op_id":"` + cmtTestOpID + `",
		"author":"` + cmtTestAuthorULID + `","created_at":"2026-05-09T12:00:00Z",
		"comment_id":"nope"
	}`)
	if _, err := ApplyCommentDeletedOverrides(raw); err == nil {
		t.Errorf("accepted bad comment_id")
	}
}

func TestApplyCommentCreatedDeterministicOutput(t *testing.T) {
	raw := goodCreatedRaw(`,"comment_id":"` + cmtTestCommentID + `"`)
	a, _, err := ApplyCommentCreatedOverrides(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := ApplyCommentCreatedOverrides(raw)
	if string(a) != string(b) {
		t.Errorf("non-deterministic output:\n a=%s\n b=%s", a, b)
	}
}
