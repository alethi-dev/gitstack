package githubinbound

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

const (
	// webhookBatchSize is how many pending deliveries the worker claims per drain.
	webhookBatchSize = 32
	// webhookMaxAttempts is how many times a delivery is retried before it is
	// parked as failed (poison-message guard).
	webhookMaxAttempts = 5
	// webhookIdlePoll bounds how long the worker sleeps when idle, so a delivery
	// is still picked up even if a Wake signal is missed.
	webhookIdlePoll = 2 * time.Second
)

// Worker drains the WebhookQueue, applying each delivery through a Receiver
// built per batch by newReceiver. Start its Job once from the serve node.
type Worker struct {
	queue       *WebhookQueue
	newReceiver func() *Receiver
	wake        chan struct{}
	now         func() time.Time
}

// NewWorker builds a worker. newReceiver is called once per drain batch to get a
// Receiver wired with the current resolve/materialize/notify hooks.
func NewWorker(queue *WebhookQueue, newReceiver func() *Receiver) *Worker {
	return &Worker{queue: queue, newReceiver: newReceiver, wake: make(chan struct{}, 1), now: time.Now}
}

// Wake nudges the worker to drain now. Non-blocking and coalescing — a wake that
// arrives mid-drain is collapsed into the buffered slot.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Job is the drain loop as a cluster job: it drains at start, again on
// every Wake, and at least every webhookIdlePoll so a missed Wake is still
// picked up. Each run keeps draining while batches come back full.
func (w *Worker) Job() jobs.Job {
	return jobs.Job{
		Name:      "github-webhook-worker",
		Scope:     jobs.Cluster,
		Interval:  webhookIdlePoll,
		Immediate: true,
		Wake:      w.wake,
		Run:       w.drain,
	}
}

// drain claims batches until one comes back short (there may be more after
// a full one) or ctx is done.
func (w *Worker) drain(ctx context.Context) {
	for w.drainOnce(ctx) == webhookBatchSize && ctx.Err() == nil {
	}
}

// drainOnce claims one batch and processes it, returning how many rows it saw.
func (w *Worker) drainOnce(ctx context.Context) int {
	rows, err := w.queue.ClaimPending(ctx, webhookBatchSize)
	if err != nil {
		log.ErrorContext(ctx, "webhook worker: claim pending", "err", err)
		return 0
	}
	if len(rows) == 0 {
		return 0
	}
	recv := w.newReceiver()
	for _, row := range rows {
		now := w.now().UnixNano()
		if _, perr := recv.Process(ctx, row.EventType, row.Payload); perr != nil {
			if merr := w.queue.MarkFailed(ctx, row.ID, webhookMaxAttempts, perr.Error(), now); merr != nil {
				log.ErrorContext(ctx, "webhook worker: mark failed", "delivery", row.DeliveryID, "err", merr)
			}
			log.WarnContext(ctx, "webhook worker: process delivery",
				"delivery", row.DeliveryID, "event", row.EventType, "attempt", row.Attempts+1, "err", perr)
			continue
		}
		if merr := w.queue.MarkDone(ctx, row.ID, now); merr != nil {
			log.ErrorContext(ctx, "webhook worker: mark done", "delivery", row.DeliveryID, "err", merr)
		}
	}
	return len(rows)
}
