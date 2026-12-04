package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

const testValidULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"
const testValidULID2 = "01HVPARNT00000000000000000"

func TestApplyLGTMGivenAccepts(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"2026-05-10T12:00:00Z","patchset":3}`,
		testValidULID, testValidULID))
	out, err := ApplyLGTMGivenOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	var probe struct {
		Patchset int `json:"patchset"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Patchset != 3 {
		t.Errorf("patchset = %d; want 3", probe.Patchset)
	}
}

func TestApplyLGTMGivenRejectsExtraFields(t *testing.T) {
	cases := []string{
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"body":"x"}`, testValidULID, testValidULID),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"anchor":{"kind":"change"}}`, testValidULID, testValidULID),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"parent_id":%q}`, testValidULID, testValidULID, testValidULID2),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"comment_id":%q}`, testValidULID, testValidULID, testValidULID2),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"thread_id":%q}`, testValidULID, testValidULID, testValidULID2),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"addressee":%q}`, testValidULID, testValidULID, testValidULID2),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":1,"message":"forbidden"}`, testValidULID, testValidULID),
	}
	for i, c := range cases {
		_, err := ApplyLGTMGivenOverrides([]byte(c))
		if !errors.Is(err, ErrInvalidLGTMOp) {
			t.Errorf("case %d err = %v; want ErrInvalidLGTMOp", i, err)
		}
	}
}

func TestApplyLGTMWithdrawnAccepts(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"lgtm_withdrawn","op_id":%q,"author":%q,"created_at":"2026-05-10T12:00:00Z"}`,
		testValidULID, testValidULID))
	out, err := ApplyLGTMWithdrawnOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	var probe struct {
		Op string `json:"op"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Op != "lgtm_withdrawn" {
		t.Errorf("op = %q; want lgtm_withdrawn", probe.Op)
	}
}

func TestApplyLGTMWithdrawnRejectsExtraFields(t *testing.T) {
	for _, field := range []string{"patchset", "body", "anchor", "parent_id", "comment_id", "thread_id", "addressee", "message"} {
		raw := []byte(fmt.Sprintf(`{"op":"lgtm_withdrawn","op_id":%q,"author":%q,"created_at":"x",%q:1}`,
			testValidULID, testValidULID, field))
		if _, err := ApplyLGTMWithdrawnOverrides(raw); !errors.Is(err, ErrInvalidLGTMOp) {
			t.Errorf("field=%s err = %v; want ErrInvalidLGTMOp", field, err)
		}
	}
}

func TestApplyRequestReReviewAccepts(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"request_re_review","op_id":%q,"author":%q,"created_at":"2026-05-10T12:00:00Z","addressee":%q,"message":"please re-check"}`,
		testValidULID, testValidULID, testValidULID2))
	out, err := ApplyRequestReReviewOverrides(raw)
	if err != nil {
		t.Fatalf("err = %v; want nil", err)
	}
	var probe struct {
		Addressee string `json:"addressee"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.Addressee != testValidULID2 {
		t.Errorf("addressee = %q; want %q", probe.Addressee, testValidULID2)
	}
	if probe.Message != "please re-check" {
		t.Errorf("message = %q", probe.Message)
	}
}

func TestApplyRequestReReviewAcceptsAbsentMessage(t *testing.T) {
	raw := []byte(fmt.Sprintf(`{"op":"request_re_review","op_id":%q,"author":%q,"created_at":"x","addressee":%q}`,
		testValidULID, testValidULID, testValidULID2))
	if _, err := ApplyRequestReReviewOverrides(raw); err != nil {
		t.Errorf("absent message err = %v; want nil", err)
	}
}

func TestApplyRequestReReviewRejectsBadAddressee(t *testing.T) {
	cases := []string{
		fmt.Sprintf(`{"op":"request_re_review","op_id":%q,"author":%q,"created_at":"x","addressee":"bad"}`, testValidULID, testValidULID),
	}
	for i, c := range cases {
		if _, err := ApplyRequestReReviewOverrides([]byte(c)); err == nil {
			t.Errorf("case %d err = nil; want addressee rejection", i)
		}
	}
}

func TestApplyRequestReReviewAllowsAbsentAddressee(t *testing.T) {
	cases := []string{
		fmt.Sprintf(`{"op":"request_re_review","op_id":%q,"author":%q,"created_at":"x"}`, testValidULID, testValidULID),
		fmt.Sprintf(`{"op":"request_re_review","op_id":%q,"author":%q,"created_at":"x","addressee":""}`, testValidULID, testValidULID),
	}
	for i, c := range cases {
		if _, err := ApplyRequestReReviewOverrides([]byte(c)); err != nil {
			t.Errorf("case %d err = %v; want nil (broadcast)", i, err)
		}
	}
}

func TestApplyRequestReReviewRejectsExtraFields(t *testing.T) {
	for _, field := range []string{"patchset", "body", "anchor", "parent_id", "comment_id", "thread_id"} {
		raw := []byte(fmt.Sprintf(`{"op":"request_re_review","op_id":%q,"author":%q,"created_at":"x","addressee":%q,%q:1}`,
			testValidULID, testValidULID, testValidULID2, field))
		if _, err := ApplyRequestReReviewOverrides(raw); !errors.Is(err, ErrInvalidLGTMOp) {
			t.Errorf("field=%s err = %v; want ErrInvalidLGTMOp", field, err)
		}
	}
}

func TestApplyLGTMGivenRejectsBadPatchset(t *testing.T) {
	cases := []string{
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x"}`, testValidULID, testValidULID),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":0}`, testValidULID, testValidULID),
		fmt.Sprintf(`{"op":"lgtm_given","op_id":%q,"author":%q,"created_at":"x","patchset":-1}`, testValidULID, testValidULID),
	}
	for i, c := range cases {
		if _, err := ApplyLGTMGivenOverrides([]byte(c)); err == nil {
			t.Errorf("case %d err = nil; want patchset rejection", i)
		}
	}
}
