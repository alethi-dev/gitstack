package issues

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A repo's trackers as its owners configure them on the settings page:
// each tracker's prefixes (the first canonical, the rest aliases), whether
// people without write see it, and which tracker new issues go to; and
// GitStack's own tracker turned off or on.

// Config is one tracker's settings as an owner sets them.
type Config struct {
	// Prefixes are the spellings its references start with, the first
	// canonical.
	Prefixes []string
	// Public is "true", "false", or "" for the tracker's default
	// (SettingPublic).
	Public string
	// Default makes it the tracker new issues go to.
	Default bool
}

// ConfigError is a setting the repo refuses, in words for the owner, and
// the connect form's field at fault ("" for none).
type ConfigError struct{ Message, Field string }

func (e *ConfigError) Error() string { return e.Message }

// Configure sets the tracker integrationID of rec to c. It refuses a
// prefix another tracker of the repo uses, the review prefix R, and a
// tracker with no prefix.
func (s *Service) Configure(ctx context.Context, rec registry.Repo, integrationID string, c Config) error {
	srcs, err := s.Sources(ctx, rec)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(srcs, func(src Source) bool { return src.In.ID == integrationID })
	if i < 0 {
		return integrations.ErrNotFound
	}
	var prefixes []string
	for _, p := range c.Prefixes {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(prefixes, p) {
			prefixes = append(prefixes, p)
		}
	}
	if len(prefixes) == 0 {
		return &ConfigError{Message: "A tracker needs a prefix."}
	}
	others := slices.Clone(srcs)
	others = slices.Delete(others, i, i+1)
	m := NewMap(others)
	for _, p := range prefixes {
		if err := m.Check(integrationID, p); err != nil {
			return &ConfigError{Message: capital(err.Error()) + "."}
		}
	}
	switch c.Public {
	case "", "true", "false":
	default:
		return &ConfigError{Message: "Visibility is public or writers only."}
	}
	settings := map[string]string{}
	for k, v := range srcs[i].In.Settings {
		settings[k] = v
	}
	settings[SettingPrefixes] = strings.Join(prefixes, " ")
	if c.Public == "" {
		delete(settings, SettingPublic)
	} else {
		settings[SettingPublic] = c.Public
	}
	if !c.Default {
		delete(settings, SettingDefault)
	}
	if c.Default {
		if _, ok := srcs[i].Tracker.(connect.Creator); !ok {
			return &ConfigError{Message: srcs[i].Label() + " does not take new issues."}
		}
		settings[SettingDefault] = "true"
		for _, o := range others {
			if o.In.Settings[SettingDefault] == "" {
				continue
			}
			os := map[string]string{}
			for k, v := range o.In.Settings {
				os[k] = v
			}
			delete(os, SettingDefault)
			if err := s.ints.SetSettings(ctx, o.In.ID, os); err != nil {
				return err
			}
		}
	}
	return s.ints.SetSettings(ctx, integrationID, settings)
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Builtins is the kinds of the trackers every repo has unless turned off
// (connect.BuiltinTracker), with their labels.
func (s *Service) Builtins() map[string]string {
	out := map[string]string{}
	for kind, t := range s.trackers {
		if _, ok := t.(connect.BuiltinTracker); ok {
			out[kind] = t.Label()
		}
	}
	return out
}

// ErrNotBuiltin is a tracker the settings page cannot turn off or on.
var ErrNotBuiltin = errors.New("issues: only a built-in tracker is turned off or on here")

// TurnOff turns rec's tracker integrationID, a built-in one, off: its
// issues stop showing, new ones are refused, and a push adding one of its
// references is refused as an unknown prefix. Off is a state of its row
// (integrations.StatusOff), never a delete: the row keeps its settings,
// and the stacks' links to its issues and the closes they owe stay, so
// turning it on again restores everything.
func (s *Service) TurnOff(ctx context.Context, rec registry.Repo, integrationID string) error {
	src, ok, err := s.sourceByID(ctx, rec, integrationID)
	if err != nil {
		return err
	}
	if !ok {
		return integrations.ErrNotFound
	}
	if _, ok := src.Tracker.(connect.BuiltinTracker); !ok {
		return ErrNotBuiltin
	}
	return s.ints.SetStatus(ctx, integrationID, integrations.StatusOff, "")
}

// TurnOn turns rec's built-in tracker of kind back on: the row it was
// turned off with, with its prefixes and settings, or for a repo that
// never had one a new row answering to the tracker's default prefixes.
// One whose prefix another tracker took meanwhile is refused.
func (s *Service) TurnOn(ctx context.Context, rec registry.Repo, kind, by string) error {
	t, ok := s.trackers.Get(kind)
	b, builtin := t.(connect.BuiltinTracker)
	if !ok || !builtin {
		return ErrNotBuiltin
	}
	m, err := s.Map(ctx, rec)
	if err != nil {
		return err
	}
	all, err := s.allSources(ctx, rec)
	if err != nil {
		return err
	}
	off := slices.IndexFunc(all, func(src Source) bool { return src.In.Kind == kind && src.Status == integrations.StatusOff })
	prefixes := b.DefaultPrefixes()
	if off >= 0 {
		prefixes = Prefixes(all[off].In)
	}
	for _, p := range prefixes {
		if err := m.Check("", p); err != nil {
			return &ConfigError{Message: fmt.Sprintf("%s: %s.", t.Label(), err)}
		}
	}
	if off >= 0 {
		return s.ints.SetStatus(ctx, all[off].In.ID, integrations.StatusActive, "")
	}
	_, err = s.ints.Create(ctx, integrations.Integration{RepoID: rec.ID, Kind: kind, Job: integrations.JobIssues,
		Settings: map[string]string{SettingPrefixes: strings.Join(prefixes, " ")}, CreatedBy: by})
	if errors.Is(err, integrations.ErrDuplicate) {
		return nil
	}
	return err
}

func (s *Service) sourceByID(ctx context.Context, rec registry.Repo, id string) (Source, bool, error) {
	all, err := s.Sources(ctx, rec)
	if err != nil {
		return Source{}, false, err
	}
	for _, src := range all {
		if src.In.ID == id {
			return src, true, nil
		}
	}
	return Source{}, false, nil
}
