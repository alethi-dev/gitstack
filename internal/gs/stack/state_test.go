package stack

import "testing"

func TestDeriveTag(t *testing.T) {
	type c struct {
		name            string
		serverStatus    string
		hasLocalPending bool
		openThreads     signalCount
		lgtms           signalCount
		want            string
	}
	cases := []c{
		{name: "merged", serverStatus: "landed", want: "merged"},
		{name: "abandoned", serverStatus: "abandoned", want: "abandoned"},
		{name: "wip:unpushed", serverStatus: "open", hasLocalPending: true, want: "draft"},
		{name: "wip:unresolved threads", serverStatus: "open", openThreads: fetched(1), lgtms: fetched(0), want: "draft"},
		{name: "review:clean+threshold not met", serverStatus: "open", openThreads: fetched(0), lgtms: fetched(0), want: "review"},
		{name: "ready:1 lgtm", serverStatus: "open", openThreads: fetched(0), lgtms: fetched(1), want: "approved"},

		// Failed fetches must not be read as zero. The bug this pins: a
		// review with LGTMs whose lgtm fetch 500s used to render [draft].
		{name: "unknown:lgtm fetch failed", serverStatus: "open", openThreads: fetched(0), lgtms: unknownCount, want: unknownTag},
		{name: "unknown:thread fetch failed", serverStatus: "open", openThreads: unknownCount, lgtms: fetched(2), want: unknownTag},
		{name: "unknown:both fetches failed", serverStatus: "open", openThreads: unknownCount, lgtms: unknownCount, want: unknownTag},

		// Facts that stand on their own still win over an unknown count.
		{name: "wip:local pending beats unknown", serverStatus: "open", hasLocalPending: true, openThreads: unknownCount, lgtms: unknownCount, want: "draft"},
		{name: "wip:known open threads beat unknown lgtm", serverStatus: "open", openThreads: fetched(3), lgtms: unknownCount, want: "draft"},
		{name: "merged:landed beats unknown", serverStatus: "landed", openThreads: unknownCount, lgtms: unknownCount, want: "merged"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveTag(signals{
				ServerStatus:    tc.serverStatus,
				HasLocalPending: tc.hasLocalPending,
				OpenThreads:     tc.openThreads,
				LGTMs:           tc.lgtms,
			})
			if got != tc.want {
				t.Fatalf("deriveTag(%+v) = %q; want %q", tc, got, tc.want)
			}
		})
	}
}

// TestOpenStateTagIgnoresSignals pins the coarse tag used by the commits view,
// which does not fetch signals: it reports the server status and nothing more.
func TestOpenStateTagIgnoresSignals(t *testing.T) {
	for status, want := range map[string]string{
		"open":      "review",
		"landed":    "merged",
		"abandoned": "abandoned",
		"":          "review",
	} {
		if got := openStateTag(status); got != want {
			t.Errorf("openStateTag(%q) = %q; want %q", status, got, want)
		}
	}
}
