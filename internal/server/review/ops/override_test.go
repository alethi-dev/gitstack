package ops

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestApplyServerOverridesOverwritesAuthor(t *testing.T) {
	in := []byte(`{"op":"comment_created","op_id":"01HV0000000000000000000001","author":"client-claimed-imposter","created_at":"1970-01-01T00:00:00Z","body":"hi"}`)
	now := time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC)
	out, env, err := ApplyServerOverrides(in, OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.Author != testAuthorULID {
		t.Errorf("envelope author = %q", env.Author)
	}
	if env.CreatedAt != "2026-05-09T12:00:00Z" {
		t.Errorf("envelope created_at = %q", env.CreatedAt)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(out, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip["author"] != testAuthorULID {
		t.Errorf("client author leaked: %v", roundTrip["author"])
	}
	if roundTrip["body"] != "hi" {
		t.Errorf("body lost: %v", roundTrip["body"])
	}
}

func TestApplyServerOverridesGeneratesOpIDIfAbsent(t *testing.T) {
	in := []byte(`{"op":"comment_created","body":"hi"}`)
	out, env, err := ApplyServerOverrides(in, OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.OpID == "" {
		t.Errorf("op_id not generated")
	}
	if !strings.Contains(string(out), env.OpID) {
		t.Errorf("op_id %q missing from %s", env.OpID, out)
	}
}

func TestApplyServerOverridesAcceptsValidClientOpID(t *testing.T) {
	in := []byte(`{"op":"comment_created","op_id":"01HV0000000000000000000001"}`)
	_, env, err := ApplyServerOverrides(in, OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.OpID != "01HV0000000000000000000001" {
		t.Errorf("op_id rewritten: %q", env.OpID)
	}
}

func TestApplyServerOverridesRejectsBadClientOpID(t *testing.T) {
	in := []byte(`{"op":"comment_created","op_id":"not-a-ulid"}`)
	_, _, err := ApplyServerOverrides(in, OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Now().UTC(),
	})
	if err == nil {
		t.Errorf("accepted bad client op_id")
	}
}

func TestApplyServerOverridesNormalizesToolName(t *testing.T) {
	in := []byte(`{"op":"comment_created","client_kind":"agent","tool_name":"Claude Code"}`)
	out, _, err := ApplyServerOverrides(in, OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"tool_name":"claude-code"`) {
		t.Errorf("tool_name not normalized: %s", out)
	}
}

func TestApplyServerOverridesRejectsMalformedJSON(t *testing.T) {
	_, _, err := ApplyServerOverrides([]byte("not json"), OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Now().UTC(),
	})
	if err == nil {
		t.Errorf("accepted non-JSON")
	}
}

func TestApplyServerOverridesRejectsBadAuthorULID(t *testing.T) {
	_, _, err := ApplyServerOverrides([]byte(`{"op":"comment_created"}`), OverrideArgs{
		AuthorULID: "not-a-ulid",
		Now:        time.Now().UTC(),
	})
	if err == nil {
		t.Errorf("accepted bad author ULID")
	}
}

func TestApplyServerOverridesIsByteDeterministic(t *testing.T) {
	in := []byte(`{"op":"comment_created","op_id":"01HV0000000000000000000001","body":"hi","client_kind":"human","tool_name":"claude-code"}`)
	args := OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Date(2026, 5, 9, 12, 0, 0, 0, time.UTC),
	}
	first, _, err := ApplyServerOverrides(in, args)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		out, _, err := ApplyServerOverrides(in, args)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != string(first) {
			t.Fatalf("non-deterministic marshaling at iter %d:\n  first %s\n  this  %s", i, first, out)
		}
	}
}

func TestApplyServerOverridesDefaultsClientKindToHuman(t *testing.T) {
	out, _, err := ApplyServerOverrides([]byte(`{"op":"comment_created"}`), OverrideArgs{
		AuthorULID: testAuthorULID,
		Now:        time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"client_kind":"human"`) {
		t.Errorf("client_kind not defaulted: %s", out)
	}
}

// An agent's token stamps client_kind "agent" whatever the client sent; a
// person's token keeps the client's value, "human" when it sent none.
func TestApplyServerOverridesClientKind(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		sent  string // the client_kind field, "" for none
		agent bool
		want  string
	}{
		{"agent token, nothing sent", "", true, "agent"},
		{"agent token claims human", "human", true, "agent"},
		{"agent token claims system", "system", true, "agent"},
		{"person, nothing sent", "", false, "human"},
		{"person sends agent", "agent", false, "agent"},
		{"person sends human", "human", false, "human"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := `{"op":"lgtm_given","patchset":1`
			if tc.sent != "" {
				in += `,"client_kind":"` + tc.sent + `"`
			}
			in += `}`
			out, env, err := ApplyServerOverrides([]byte(in), OverrideArgs{AuthorULID: testAuthorULID, Now: now, Agent: tc.agent})
			if err != nil {
				t.Fatal(err)
			}
			if env.ClientKind != tc.want {
				t.Errorf("envelope client_kind = %q; want %q", env.ClientKind, tc.want)
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatal(err)
			}
			if m["client_kind"] != tc.want {
				t.Errorf("written client_kind = %v; want %q", m["client_kind"], tc.want)
			}
		})
	}
}
