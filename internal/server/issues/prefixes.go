package issues

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// SettingPrefixes is the Settings key of the spellings a tracker's
// references start with, space separated, the first canonical ("#",
// "I", "ENG-"). A tracker whose row has none answers to no reference.
const SettingPrefixes = "prefixes"

// Prefixes is in's prefixes, the canonical one first.
func Prefixes(in connect.Integration) []string { return strings.Fields(in.Settings[SettingPrefixes]) }

// reviewPrefix is the prefix of a review (R12), which no tracker may use.
const reviewPrefix = "R"

// Ref is a reference resolved to its tracker: an issue_links row's
// tracker and key.
type Ref struct {
	IntegrationID string
	Kind          string
	Key           string
}

// Map is a repo's prefix map: each prefix of its trackers, to the
// tracker. Resolving is syntax only: it never calls a tracker.
type Map struct {
	entries []mapEntry // longest prefix first
}

type mapEntry struct {
	prefix  string
	in      connect.Integration
	status  string
	tracker connect.Tracker
}

// Map reads rec's prefix map from its trackers' rows.
func (s *Service) Map(ctx context.Context, rec registry.Repo) (Map, error) {
	srcs, err := s.Sources(ctx, rec)
	if err != nil {
		return Map{}, err
	}
	return NewMap(srcs), nil
}

// NewMap is the prefix map of a repo's sources, oldest first. A prefix two
// sources claim (which setting a prefix refuses) goes to the older one.
func NewMap(srcs []Source) Map {
	var m Map
	seen := map[string]bool{}
	for _, src := range srcs {
		if src.Tracker == nil {
			continue
		}
		for _, p := range Prefixes(src.In) {
			if seen[p] {
				continue
			}
			seen[p] = true
			m.entries = append(m.entries, mapEntry{prefix: p, in: src.In, status: src.Status, tracker: src.Tracker})
		}
	}
	slices.SortStableFunc(m.entries, func(a, b mapEntry) int { return len(b.prefix) - len(a.prefix) })
	return m
}

// Prefixes is every prefix the map knows, sorted.
func (m Map) Prefixes() []string {
	out := make([]string, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, e.prefix)
	}
	slices.Sort(out)
	return out
}

// UnknownPrefixError is a reference whose prefix no tracker of the repo
// answers to.
type UnknownPrefixError struct {
	Ref      string
	Prefixes []string
}

func (e *UnknownPrefixError) Error() string {
	if len(e.Prefixes) == 0 {
		return fmt.Sprintf("%s: this repo has no issue tracker", e.Ref)
	}
	return fmt.Sprintf("%s: no issue tracker of this repo uses that prefix (its prefixes: %s)", e.Ref, strings.Join(e.Prefixes, ", "))
}

// BadKeyError is a reference whose tracker refuses its key.
type BadKeyError struct {
	Ref, Label string
}

func (e *BadKeyError) Error() string {
	return fmt.Sprintf("%s is not a %s issue reference", e.Ref, e.Label)
}

// Resolve reads ref ("#12", "ENG-12") as its tracker and key: the longest
// prefix that starts it, then the tracker's key syntax.
func (m Map) Resolve(ref string) (Ref, error) {
	for _, e := range m.entries {
		key, ok := strings.CutPrefix(ref, e.prefix)
		if !ok {
			continue
		}
		if !e.tracker.ValidKey(e.in, key) {
			return Ref{}, &BadKeyError{Ref: ref, Label: e.tracker.Label()}
		}
		return Ref{IntegrationID: e.in.ID, Kind: e.in.Kind, Key: key}, nil
	}
	return Ref{}, &UnknownPrefixError{Ref: ref, Prefixes: m.Prefixes()}
}

// Canonical is the reference to key of the tracker integrationID as people
// type it now: its canonical prefix and the key; false when the map has
// no such tracker.
func (m Map) Canonical(integrationID, key string) (string, bool) {
	for _, e := range m.entries {
		if e.in.ID == integrationID {
			return Prefixes(e.in)[0] + key, true
		}
	}
	return "", false
}

// Check refuses prefix for the tracker integrationID when it is empty,
// holds a space, is the review prefix R, or another tracker of the repo
// uses it.
func (m Map) Check(integrationID, prefix string) error {
	switch {
	case prefix == "" || strings.ContainsAny(prefix, " \t\n"):
		return fmt.Errorf("a prefix is one word")
	case strings.EqualFold(prefix, reviewPrefix):
		return fmt.Errorf("%s is the prefix of reviews (R12)", prefix)
	}
	for _, e := range m.entries {
		if e.prefix == prefix && e.in.ID != integrationID {
			return fmt.Errorf("%s is the prefix of this repo's %s issues", prefix, e.source().Label())
		}
	}
	return nil
}

func (e mapEntry) source() Source { return Source{Tracker: e.tracker, In: e.in, Status: e.status} }

// Source is the source integrationID names in the map; false when none.
func (m Map) Source(integrationID string) (Source, bool) {
	for _, e := range m.entries {
		if e.in.ID == integrationID {
			return Source{Tracker: e.tracker, In: e.in, Status: e.status}, true
		}
	}
	return Source{}, false
}

// ResolvePath is the source and key of an issue page's last path segment
// (IssuePath): a bare number reads as "#<n>", as GitHub's pages always
// have; anything else is a reference.
func (m Map) ResolvePath(seg string) (Source, string, error) {
	ref := seg
	if seg != "" && strings.Trim(seg, "0123456789") == "" {
		ref = "#" + seg
	}
	r, err := m.Resolve(ref)
	if err != nil {
		return Source{}, "", err
	}
	src, _ := m.Source(r.IntegrationID)
	return src, r.Key, nil
}
