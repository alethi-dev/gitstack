package issues

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Outside trackers an owner connects on the settings page: the kinds
// whose connect form asks for settings (connect.Tracker.Setup), the HTTP
// kind today. A connect checks the form with the tracker, makes the
// tracker's signing secret (shown once, as a CI webhook's is) and adds
// the repo's row; removing one deletes the row, and the stacks' links to
// its issues with it.

// FieldPrefix is the connect form's field for the tracker's prefix, which
// core keeps (SettingPrefixes) beside the tracker's own fields.
const FieldPrefix = "prefix"

// Setup is one kind's connect form.
type Setup struct {
	Kind, Label string
	Fields      []connect.Field
}

// Setups is the connect form of every kind of tracker an owner connects
// here, by label.
func (s *Service) Setups() []Setup {
	var out []Setup
	for kind, t := range s.trackers {
		if t == nil || len(t.Setup()) == 0 {
			continue
		}
		out = append(out, Setup{Kind: kind, Label: t.Label(), Fields: t.Setup()})
	}
	slices.SortFunc(out, func(a, b Setup) int { return strings.Compare(a.Label, b.Label) })
	return out
}

// Connectable reports whether src is a tracker an owner connected here,
// which the settings page removes.
func Connectable(src Source) bool { return src.Tracker != nil && len(src.Tracker.Setup()) > 0 }

// Connected is a tracker just connected: its row, its name, and its
// signing secret.
type Connected struct {
	ID, Label, Secret string
}

// Connect adds a tracker of kind to rec from the connect form's values:
// FieldPrefix and the tracker's own fields. A refusal is a *ConfigError
// naming the field at fault.
func (s *Service) Connect(ctx context.Context, rec registry.Repo, kind string, values map[string]string, by string) (Connected, error) {
	t, ok := s.trackers.Get(kind)
	if !ok || len(t.Setup()) == 0 {
		return Connected{}, &ConfigError{Message: "This server cannot connect that tracker."}
	}
	prefix := strings.TrimSpace(values[FieldPrefix])
	if prefix == "" {
		return Connected{}, &ConfigError{Field: FieldPrefix, Message: "Enter the prefix its references start with, like ENG-."}
	}
	m, err := s.Map(ctx, rec)
	if err != nil {
		return Connected{}, err
	}
	if err := m.Check("", prefix); err != nil {
		return Connected{}, &ConfigError{Field: FieldPrefix, Message: capital(err.Error()) + "."}
	}
	settings, secrets := map[string]string{}, map[string]string{}
	for _, f := range t.Setup() {
		if f.Secret {
			secrets[f.Key] = strings.TrimSpace(values[f.Key])
		} else {
			settings[f.Key] = strings.TrimSpace(values[f.Key])
		}
	}
	v, err := t.Validate(ctx, settings, secrets)
	if err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) {
			return Connected{}, &ConfigError{Field: ce.Field, Message: ce.Message}
		}
		return Connected{}, err
	}
	secret, err := auth.NewToken()
	if err != nil {
		return Connected{}, err
	}
	secrets[connect.WebhookSecret] = secret
	stored := map[string]string{}
	for k, val := range v.Settings {
		stored[k] = val
	}
	stored[SettingPrefixes] = prefix
	in, err := s.ints.Create(ctx, integrations.Integration{RepoID: rec.ID, Kind: kind, Job: integrations.JobIssues,
		RemoteID: v.RemoteID, Settings: stored, Secrets: secrets, CreatedBy: by})
	if errors.Is(err, integrations.ErrDuplicate) {
		return Connected{}, &ConfigError{Field: "url", Message: "This repo is already connected to " + v.RemoteID + "."}
	}
	if err != nil {
		return Connected{}, err
	}
	label := Source{Tracker: t, In: connect.Integration{Kind: kind, Settings: stored}}.Label()
	return Connected{ID: in.ID, Label: label, Secret: secret}, nil
}

// Remove deletes rec's tracker integrationID, one an owner connected
// (Connectable). The stacks' links to its issues and the closes they owe
// go with it; its issues stay at the tracker.
func (s *Service) Remove(ctx context.Context, rec registry.Repo, integrationID string) error {
	src, ok, err := s.sourceByID(ctx, rec, integrationID)
	if err != nil {
		return err
	}
	if !ok {
		return integrations.ErrNotFound
	}
	if !Connectable(src) {
		return ErrNotConnectable
	}
	return s.ints.Delete(ctx, integrationID)
}

// ErrNotConnectable is a tracker the settings page cannot remove: GitHub's
// (unlink the repo) or a built-in one (turn it off).
var ErrNotConnectable = errors.New("issues: only a tracker connected on the settings page is removed there")

// Check asks rec's tracker integrationID for one issue, as the list
// would, within SourceTimeout: nil when it answers. A broken tracker that
// answers is active again, so its links and closes go out.
func (s *Service) Check(ctx context.Context, rec registry.Repo, integrationID string) error {
	src, ok, err := s.sourceByID(ctx, rec, integrationID)
	if err != nil {
		return err
	}
	if !ok {
		return integrations.ErrNotFound
	}
	if _, err := listSource(ctx, src, connect.IssueQuery{Limit: 1}); err != nil {
		return err
	}
	if src.Status == integrations.StatusBroken {
		return s.ints.SetStatus(ctx, integrationID, integrations.StatusActive, "")
	}
	return nil
}
