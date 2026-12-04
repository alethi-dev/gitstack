package githubinbound

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func TestWebhookQueueCountPending(t *testing.T) {
	q := NewWebhookQueue(dbtest.Open(t))
	ctx := context.Background()

	if n, err := q.CountPending(ctx); err != nil || n != 0 {
		t.Fatalf("empty CountPending = (%d, %v), want (0, nil)", n, err)
	}

	for _, id := range []string{"d1", "d2", "d3"} {
		if err := q.Enqueue(ctx, id, "issues", []byte(issuesOpenedPayload), 1); err != nil {
			t.Fatalf("Enqueue %s: %v", id, err)
		}
	}

	if n, err := q.CountPending(ctx); err != nil || n != 3 {
		t.Fatalf("CountPending after 3 enqueues = (%d, %v), want (3, nil)", n, err)
	}
}
