package issues

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Following an issue (issue_subscriptions): GitStack's own tracker
// subscribes whoever files, comments on or is assigned an issue; the
// issue page subscribes and unsubscribes by hand. Subscribers get the
// issue emails (package issuemail).

// Subscribed reports whether userID follows key of the tracker
// integrationID.
func (s *Service) Subscribed(ctx context.Context, integrationID, key, userID string) (bool, error) {
	if s == nil || userID == "" {
		return false, nil
	}
	row, err := s.q.GetIssueSubscription(ctx, db.GetIssueSubscriptionParams{IntegrationID: integrationID, IssueKey: key, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return row.Subscribed, err
}

// Subscribe follows key of the tracker integrationID on rec for userID,
// or stops following it.
func (s *Service) Subscribe(ctx context.Context, rec registry.Repo, integrationID, key, userID string, on bool) error {
	return s.qw.SetIssueSubscription(ctx, db.SetIssueSubscriptionParams{RepoID: rec.ID, IntegrationID: integrationID,
		IssueKey: key, UserID: userID, Subscribed: on, Now: s.now().UTC().Format(issueevents.TimeFormat)})
}

// AssignedIssue is an open GitStack issue someone is assigned, for their
// Queue.
type AssignedIssue struct {
	RepoID, IntegrationID string
	// Key is the tracker's key ("12"); Ref the issue as people type it now
	// ("I12").
	Key, Ref  string
	Title     string
	UpdatedAt time.Time
}

// assignedMax caps the issues Assigned reads.
const assignedMax = 50

// Assigned is the open issues userULID is assigned, on repos whose
// GitStack issues are on, newest update first. The caller decides which
// repos the person still reads.
func (s *Service) Assigned(ctx context.Context, userULID string) ([]AssignedIssue, error) {
	if s == nil || userULID == "" {
		return nil, nil
	}
	rows, err := s.q.ListAssignedOpenIssues(ctx, db.ListAssignedOpenIssuesParams{UserID: userULID, MaxRows: assignedMax})
	if err != nil {
		return nil, err
	}
	out := make([]AssignedIssue, 0, len(rows))
	for _, r := range rows {
		settings := map[string]string{}
		_ = json.Unmarshal([]byte(r.SettingsJSON), &settings)
		key := strconv.FormatInt(r.Number, 10)
		prefix := "I"
		if p := Prefixes(connect.Integration{Settings: settings}); len(p) > 0 {
			prefix = p[0]
		}
		at, _ := time.Parse(time.RFC3339Nano, r.UpdatedAt)
		out = append(out, AssignedIssue{RepoID: r.RepoID, IntegrationID: r.IntegrationID, Key: key, Ref: prefix + key, Title: r.Title, UpdatedAt: at})
	}
	return out, nil
}
