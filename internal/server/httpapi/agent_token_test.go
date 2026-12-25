package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// An LGTM written with an agent's token (gs login --agent) is stamped
// client_kind "agent" even when the client claims to be a person; one
// written with the same account's person token keeps what the client sent.
func TestAgentTokenStampsClientKind(t *testing.T) {
	t.Parallel()
	c, _ := newWriteRepo(t)
	c.charStack(t, c.bob.ULID, 2, "")
	const aliceAgentToken = "alice-agent-token"
	dULID, _ := ulid.New()
	if err := devices.NewPostgresStore(c.db).Create(context.Background(), devices.Device{
		ULID: dULID, UserULID: c.alice.ULID, Name: "alice-agent",
		TokenHash: auth.HashToken(aliceAgentToken), CreatedAt: c.alice.CreatedAt, Agent: true,
	}); err != nil {
		t.Fatal(err)
	}

	c.do(t, aliceAgentToken, "POST", "reviews/R1/submit", `{"ops":[{"op":"lgtm_given","patchset":1,"client_kind":"human"}]}`)
	c.do(t, aliceAgentToken, "POST", "reviews/R2/submit", `{"verdict":"lgtm"}`)
	c.do(t, aliceToken, "POST", "reviews/R1/submit", comment(newOpULID(t), "from a person"))

	want := map[string]string{"R1/lgtm_given": "agent", "R2/lgtm_given": "agent", "R1/comment_created": "human"}
	got := map[string]string{}
	h := storetest.MustOpen(t, c.bare)
	for _, id := range []string{"R1", "R2"} {
		authors, err := h.ReviewOps(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range authors {
			for _, raw := range a.Ops {
				var op struct {
					Op         string `json:"op"`
					ClientKind string `json:"client_kind"`
				}
				if err := json.Unmarshal(raw, &op); err != nil {
					t.Fatal(err)
				}
				got[id+"/"+op.Op] = op.ClientKind
			}
		}
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s client_kind = %q; want %q (all: %v)", k, got[k], v, got)
		}
	}
}
