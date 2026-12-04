package main

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestPushedStackReview(t *testing.T) {
	row := func(id, tip string) manifest.ManifestRow { return manifest.ManifestRow{ReviewID: id, TipSHA: tip} }
	server := &manifest.Manifest{BranchTip: "b", Reviews: []manifest.ManifestRow{row("R1", "a"), row("R2", "b")}}
	cases := []struct {
		name          string
		local, server *manifest.Manifest
		want          string
	}{
		{"no server stack", server, nil, ""},
		{"server stack has no reviews", nil, &manifest.Manifest{}, ""},
		{"no local stack follows the server", nil, server, "R1"},
		{"local matches the server", &manifest.Manifest{BranchTip: "b", Reviews: []manifest.ManifestRow{row("R1", "a"), row("R2", "b")}}, server, "R1"},
		{"unpushed carve on top", &manifest.Manifest{BranchTip: "c", Reviews: []manifest.ManifestRow{row("R1", "a"), row("R2", "b"), row("R3", "c")}}, server, ""},
		{"unpushed amend", &manifest.Manifest{BranchTip: "b2", Reviews: []manifest.ManifestRow{row("R1", "a2"), row("R2", "b2")}}, server, ""},
	}
	for _, tc := range cases {
		if got := pushedStackReview(tc.local, tc.server); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
