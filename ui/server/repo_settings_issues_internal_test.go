package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// paintTracker is a tracker whose labels' colors are set here, kept in
// memory.
type paintTracker struct {
	connect.Tracker
	colors map[string]string
}

func (p paintTracker) Label() string { return "GitStack" }
func (p paintTracker) Edit(context.Context, connect.Integration, string, connect.IssueEdit, connect.Actor) (connect.Issue, error) {
	return connect.Issue{}, nil
}
func (p paintTracker) Labels(context.Context, connect.Integration) ([]connect.Label, error) {
	var out []connect.Label
	for n, c := range p.colors {
		out = append(out, connect.Label{Name: n, Color: c})
	}
	return out, nil
}
func (p paintTracker) SetLabelColor(_ context.Context, _ connect.Integration, name, color string) error {
	if _, ok := p.colors[name]; !ok {
		return connect.ErrNoLabel
	}
	p.colors[name] = color
	return nil
}

// fakeIssueSettings answers Sources with fixed sources.
type fakeIssueSettings struct {
	IssueSettings
	srcs []issues.Source
}

func (f fakeIssueSettings) Sources(context.Context, registry.Repo) ([]issues.Source, error) {
	return f.srcs, nil
}

// A label's color is set from the settings page's color box ("#rrggbb")
// on the tracker that paints it, and refused when it is not a color or
// names no label.
func TestSetIssueLabelColor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tr := paintTracker{colors: map[string]string{"bug": "d73a4a"}}
	gh := issues.Source{Tracker: noTagTracker{}, In: connect.Integration{ID: "01GH", Kind: "github"}}
	own := issues.Source{Tracker: tr, In: connect.Integration{ID: "01GS", Kind: "gitstack"}}
	s := &Server{opts: Options{IssueSettings: fakeIssueSettings{srcs: []issues.Source{gh, own}}}}
	rec := &registry.Repo{Namespace: "acme", Name: "web"}

	if err := s.setIssueLabelColor(ctx, rec, "01GS", "bug", "0e8a16"); err != nil || tr.colors["bug"] != "0e8a16" {
		t.Fatalf("set = %v, colors %v", err, tr.colors)
	}
	if err := s.setIssueLabelColor(ctx, rec, "01GS", "bug", "green"); !errors.Is(err, errBadLabelColor) {
		t.Errorf("a word for a color = %v", err)
	}
	if err := s.setIssueLabelColor(ctx, rec, "01GS", "docs", "0e8a16"); !errors.Is(err, connect.ErrNoLabel) {
		t.Errorf("an unknown label = %v", err)
	}
	if err := s.setIssueLabelColor(ctx, rec, "01GH", "bug", "0e8a16"); !errors.Is(err, connect.ErrNoLabel) {
		t.Errorf("GitHub's labels = %v; want ErrNoLabel, they are set on GitHub", err)
	}
	labels := trackerLabels(ctx, own)
	if len(labels) != 1 || labels[0].Color != "#0e8a16" || labels[0].Chip.Tint == "" {
		t.Errorf("settings labels = %+v", labels)
	}
	if got := trackerLabels(ctx, gh); got != nil {
		t.Errorf("GitHub's labels on the settings page = %+v", got)
	}
}

// A failed Check says why in words, not as a Go error chain.
func TestCheckFailure(t *testing.T) {
	dial := &url.Error{Op: "Post", URL: "http://127.0.0.1:9/x", Err: &net.OpError{Op: "dial", Err: errors.New("connect: connection refused")}}
	for err, want := range map[error]string{
		&connect.Error{Message: "The adapter refused GitStack's signature (401)."}: "The adapter refused GitStack's signature (401).",
		dial: "GitStack could not connect to it.",
		fmt.Errorf("webhook: %w", &url.Error{Op: "Post", Err: &net.OpError{Op: "dial", Err: webhook.ErrRefusedAddress}}): "GitStack does not call that address.",
		context.DeadlineExceeded:                            "it took longer than 2s.",
		errors.New("httptracker: the adapter answered 500"): "the adapter answered 500.",
	} {
		if got := checkFailure(err); got != want {
			t.Errorf("checkFailure(%v) = %q, want %q", err, got, want)
		}
	}
}
