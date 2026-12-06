package server

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Every starting policy is a script that runs, with the first builder's
// check or with it commented out, and lets owners land.
func TestPolicyStartersRun(t *testing.T) {
	t.Parallel()
	for _, builders := range [][]views.RepoSettingsBuilder{nil, {{Name: "gha", UsedBy: []string{"lint", "test"}}}, {{Name: "hook"}}} {
		check := starterCheck(builders)
		for _, st := range policyStarters {
			src := []byte(starterScript(st, check))
			res, err := policyscript.Run(context.Background(), src, policyscript.Input{ID: "R1", Agent: true, IsLane: true})
			if err != nil {
				t.Fatalf("%s with %q: %v\n%s", st.Key, check, err, src)
			}
			if res.OwnersBypass == nil || !*res.OwnersBypass {
				t.Errorf("%s: owners may not land", st.Key)
			}
			if !strings.Contains(string(src), "# Repo owners may land a review before it meets these rules.\nOWNERS_BYPASS = True\n") {
				t.Errorf("%s: OWNERS_BYPASS without its comment:\n%s", st.Key, src)
			}
		}
	}
	if got := starterCheck([]views.RepoSettingsBuilder{{Name: "gha", UsedBy: []string{"lint", "test"}}}); got != `check("lint", by = "gha"),` {
		t.Errorf("check from the first builder = %s", got)
	}
	if got := starterCheck([]views.RepoSettingsBuilder{{Name: "hook"}}); got != `check("build", by = "hook"),` {
		t.Errorf("check from a builder no script uses = %s", got)
	}
	if got := starterCheck(nil); !strings.HasPrefix(got, "# check(") {
		t.Errorf("check with no builder = %s", got)
	}
}
