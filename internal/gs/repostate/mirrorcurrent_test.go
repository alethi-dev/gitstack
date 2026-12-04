package repostate

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestMirrorCurrent(t *testing.T) {
	const (
		t1 = "1111111111111111111111111111111111111111"
		t2 = "2222222222222222222222222222222222222222"
		t3 = "3333333333333333333333333333333333333333"
	)
	mirror := &manifest.Manifest{Branch: "feat", BranchTip: t3, Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: t1}, {ReviewID: "R2", TipSHA: t2}, {ReviewID: "R3", TipSHA: t3},
	}}
	open := func(ids ...string) []reviewclient.ReviewSummary {
		var out []reviewclient.ReviewSummary
		for _, id := range ids {
			out = append(out, reviewclient.ReviewSummary{ReviewID: id, Status: "open"})
		}
		return out
	}
	server := func(rows ...manifest.ManifestRow) *manifest.Manifest {
		return &manifest.Manifest{Branch: "feat", BranchTip: rows[len(rows)-1].TipSHA, Reviews: rows}
	}
	cases := []struct {
		name                  string
		bm                    *reviewclient.BranchManifest
		current, exceptClosed bool
	}{
		{
			name:    "same manifest",
			bm:      &reviewclient.BranchManifest{Manifest: server(mirror.Reviews...), Reviews: open("R1", "R2", "R3")},
			current: true,
		},
		{
			name: "upper review folded away on the server",
			bm: &reviewclient.BranchManifest{
				Manifest: server(manifest.ManifestRow{ReviewID: "R1", TipSHA: t1}, manifest.ManifestRow{ReviewID: "R2", TipSHA: t2}),
				Reviews:  append(open("R1", "R2"), reviewclient.ReviewSummary{ReviewID: "R3", Status: "abandoned"}),
			},
			current: true, exceptClosed: true,
		},
		{
			name:    "a review moved",
			bm:      &reviewclient.BranchManifest{Manifest: server(manifest.ManifestRow{ReviewID: "R1", TipSHA: t2}, manifest.ManifestRow{ReviewID: "R2", TipSHA: t2}, manifest.ManifestRow{ReviewID: "R3", TipSHA: t3}), Reviews: open("R1", "R2", "R3")},
			current: false,
		},
		{
			name: "a landed review and a restacked rest",
			bm: &reviewclient.BranchManifest{
				Manifest: server(manifest.ManifestRow{ReviewID: "R2", TipSHA: t1}, manifest.ManifestRow{ReviewID: "R3", TipSHA: t3}),
				Reviews:  append(open("R2", "R3"), reviewclient.ReviewSummary{ReviewID: "R1", Status: "landed"}),
			},
			current: false,
		},
		{
			name: "fixes changed",
			bm: &reviewclient.BranchManifest{
				Manifest: &manifest.Manifest{Branch: "feat", BranchTip: t3, Reviews: mirror.Reviews, Fixes: manifest.Refs{"#7"}},
				Reviews:  open("R1", "R2", "R3"),
			},
			current: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MirrorCurrent(mirror, tc.bm); got != tc.current {
				t.Errorf("MirrorCurrent = %v; want %v", got, tc.current)
			}
			if got := MirrorCurrentExceptClosed(mirror, tc.bm); got != tc.exceptClosed {
				t.Errorf("MirrorCurrentExceptClosed = %v; want %v", got, tc.exceptClosed)
			}
		})
	}
	if MirrorCurrent(nil, &reviewclient.BranchManifest{Manifest: mirror}) {
		t.Error("no mirror must never read as current")
	}
}
