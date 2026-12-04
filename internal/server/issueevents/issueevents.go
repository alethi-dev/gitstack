// Package issueevents is an issue's history beside its comments
// (issue_events): who labeled, assigned, retitled, closed or reopened it,
// and which stacks named it. GitStack's own tracker
// (connect/gitstackissues) records its changes in the transaction that
// makes them; core (package issues) records the links a push makes and
// drops. The issue page interleaves the events with the comments, and the
// issue emails read what happened since a subscriber's last one.
//
// An event names its issue as core does: the tracker's integration and the
// tracker's own key, so a link reads the same for every tracker.
package issueevents

import (
	"context"
	"encoding/json"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Kinds of event.
const (
	// Labeled: labels were put on (Added) or taken off (Removed).
	Labeled = "labeled"
	// Assigned: people were assigned (Added) or unassigned (Removed), as
	// account ULIDs.
	Assigned = "assigned"
	// Retitled: the title changed From one To another.
	Retitled = "retitled"
	// Closed: the issue closed with Reason; a duplicate names DuplicateOf
	// ("<integration id>/<key>"); a close by a completed stack names its
	// Branch and the Reviews that landed.
	Closed = "closed"
	// Reopened: the issue opened again.
	Reopened = "reopened"
	// Linked: a push named the issue under --fixes for the stack on
	// Branch, whose top review was Review.
	Linked = "linked"
	// Unlinked: a push took the reference out of the stack on Branch.
	Unlinked = "unlinked"
	// Commented: Comment was posted. The page shows the comment itself;
	// the emails read the event.
	Commented = "commented"
)

// TimeFormat is how events keep time: fixed width, as the issues tables
// do, so events and comments sort together as they read.
const TimeFormat = "2006-01-02T15:04:05.000000Z"

// Data is what an event says changed; each kind fills its own fields.
type Data struct {
	Added       []string `json:"added,omitempty"`
	Removed     []string `json:"removed,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	DuplicateOf string   `json:"duplicate_of,omitempty"`
	Branch      string   `json:"branch,omitempty"`
	Review      string   `json:"review,omitempty"`
	Reviews     []string `json:"reviews,omitempty"`
	Comment     string   `json:"comment,omitempty"`
}

// Event is one row of an issue's history.
type Event struct {
	ID            string
	RepoID        string
	IntegrationID string
	Key           string
	// ActorID is the account that made the change, "" for GitStack.
	ActorID string
	Kind    string
	Data    Data
	At      time.Time
}

// Issue names one issue as core does.
type Issue struct {
	RepoID, IntegrationID, Key string
}

// Record writes one event on q (a transaction's, to record it with the
// change), at at.
func Record(ctx context.Context, q *db.Queries, iss Issue, actorID, kind string, data Data, at time.Time) error {
	id, err := ulid.New()
	if err != nil {
		return err
	}
	body, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return q.InsertIssueEvent(ctx, db.InsertIssueEventParams{
		ID: id, RepoID: iss.RepoID, IntegrationID: iss.IntegrationID, IssueKey: iss.Key,
		ActorID: actorID, Kind: kind, DataJson: string(body), CreatedAt: at.UTC().Format(TimeFormat),
	})
}

// List is one issue's events, oldest first.
func List(ctx context.Context, q *db.Queries, integrationID, key string) ([]Event, error) {
	rows, err := q.ListIssueEvents(ctx, db.ListIssueEventsParams{IntegrationID: integrationID, IssueKey: key})
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

func fromRow(r db.IssueEvent) Event {
	e := Event{ID: r.ID, RepoID: r.RepoID, IntegrationID: r.IntegrationID, Key: r.IssueKey, ActorID: r.ActorID, Kind: r.Kind}
	_ = json.Unmarshal([]byte(r.DataJson), &e.Data)
	e.At, _ = time.Parse(time.RFC3339Nano, r.CreatedAt)
	return e
}
