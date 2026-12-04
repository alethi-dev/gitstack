package mirrorgit

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// incomingTagPrefix is the tracking namespace PullTags fetches GitHub's tags
// into before deciding which of them GitStack takes.
const incomingTagPrefix = "refs/gitstack/github-incoming-tags/"

// zeroOID is the all-zeros object id: as update-ref's old value, the ref
// must not exist yet.
const zeroOID = "0000000000000000000000000000000000000000"

// Per-tag pull outcomes.
const (
	// TagCreated: the tag was only on GitHub and is now in GitStack too.
	TagCreated = "created"
	// TagUpToDate: both sides have the tag at the same object.
	TagUpToDate = "up-to-date"
	// TagConflict: both sides have the tag at different objects. GitStack
	// keeps its own; tags never move.
	TagConflict = "conflict"
	// TagLocalOnly: GitHub lacks a tag GitStack has (never made there, or
	// deleted there). GitStack keeps it. Only a pull of every tag reports
	// it.
	TagLocalOnly = "local-only"
)

// TagAction is the outcome PullTags computed for one tag. Local and GitHub
// are the objects the tag names on each side before the pull ("" when
// absent): a commit for a lightweight tag, the tag object for an annotated
// one.
type TagAction struct {
	Tag    string `json:"tag"`
	Local  string `json:"local,omitempty"`
	GitHub string `json:"github,omitempty"`
	Action string `json:"action"`
}

// TagPullOptions tunes a PullTags run.
type TagPullOptions struct {
	// Tags restricts the pull to these tag names (without refs/tags/);
	// empty pulls every tag GitHub has.
	Tags []string
	// DryRun computes the per-tag plan without creating any tag. The fetch
	// still writes objects.
	DryRun bool
}

// PullTags fetches GitHub's tags into bare and creates each one GitStack
// lacks, objects included. It never moves or deletes a tag GitStack has:
// one GitHub has at another object is reported TagConflict and left. With
// no opts.Tags, tags only GitStack has are reported TagLocalOnly; a named
// tag GitHub lacks fails the pull. remote is a fetch URL (credentials
// embedded) or a local path.
//
// No reachability rule applies: GitHub is the source of these tags, and a
// tag's commit may sit on a branch GitStack does not have.
func PullTags(ctx context.Context, bare, remote string, opts TagPullOptions) ([]TagAction, error) {
	if err := gitcmd.ValidateRemote(remote); err != nil {
		return nil, err
	}
	for _, name := range opts.Tags {
		if err := ValidTagName(ctx, name); err != nil {
			return nil, err
		}
	}
	// --no-tags: only the refspecs below are fetched, never the tags git
	// would follow on its own. A named tag GitHub lacks fails the fetch.
	args := []string{"fetch", "--no-tags", "--no-write-fetch-head", remote}
	if len(opts.Tags) == 0 {
		args = append(args, "+refs/tags/*:"+incomingTagPrefix+"*")
	}
	for _, name := range opts.Tags {
		args = append(args, "+refs/tags/"+name+":"+incomingTagPrefix+name)
	}
	defer cleanupIncomingTags(ctx, bare)
	if _, err := gitNetOut(ctx, bare, args...); err != nil {
		return nil, err
	}
	github, err := refMap(ctx, bare, incomingTagPrefix)
	if err != nil {
		return nil, err
	}
	local, err := refMap(ctx, bare, "refs/tags/")
	if err != nil {
		return nil, err
	}

	var names []string
	if len(opts.Tags) > 0 {
		seen := map[string]bool{}
		for _, name := range opts.Tags {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	} else {
		seen := map[string]bool{}
		for _, set := range []map[string]string{github, local} {
			for name := range set {
				if !seen[name] {
					seen[name] = true
					names = append(names, name)
				}
			}
		}
	}
	sort.Strings(names)

	out := make([]TagAction, 0, len(names))
	for _, name := range names {
		gh, hasGH := github[name]
		loc, hasLoc := local[name]
		act := TagAction{Tag: name, Local: loc, GitHub: gh}
		switch {
		case !hasGH:
			act.Action = TagLocalOnly
		case !hasLoc:
			act.Action = TagCreated
			if !opts.DryRun {
				// Create only: the zero old value refuses a tag that
				// appeared since the listing above.
				if _, err := gitOut(ctx, bare, "update-ref", "refs/tags/"+name, gh, zeroOID); err != nil {
					return nil, err
				}
			}
		case loc == gh:
			act.Action = TagUpToDate
		default:
			act.Action = TagConflict
		}
		out = append(out, act)
	}
	return out, nil
}

// LocalTags returns the objects bare's tags name, by tag name (without
// refs/tags/), for the names given. A name bare lacks is left out.
func LocalTags(ctx context.Context, bare string, names []string) (map[string]string, error) {
	all, err := refMap(ctx, bare, "refs/tags/")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		if sha, ok := all[name]; ok {
			out[name] = sha
		}
	}
	return out, nil
}

// ValidTagName refuses a tag name git would not accept as refs/tags/<name>,
// and one with refspec glob characters, which would widen a fetch.
func ValidTagName(ctx context.Context, name string) error {
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "*?[") {
		return fmt.Errorf("invalid tag name %q", name)
	}
	if err := gitcmd.Command(ctx, gitcmd.Options{}, "check-ref-format", "refs/tags/"+name).Run(); err != nil {
		return fmt.Errorf("invalid tag name %q", name)
	}
	return nil
}

func cleanupIncomingTags(ctx context.Context, bare string) {
	m, err := refMap(ctx, bare, incomingTagPrefix)
	if err != nil {
		return
	}
	for name := range m {
		_, _ = gitOut(ctx, bare, "update-ref", "-d", incomingTagPrefix+name)
	}
}
