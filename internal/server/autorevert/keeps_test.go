package autorevert

import "testing"

// An open red keeps the build of every commit it waits on a result for.
func TestRedDependsOn(t *testing.T) {
	r := Red{TopSHA: "top", Data: Data{BaseSHA: "base", Cursor: "cursor", Above: "above", Path: []string{"walked"},
		Culprits: []string{"culprit"}, RevertTip: "revert", Probed: "probed",
		Failing: []CheckRun{{SHA: "failing"}}, CursorAsked: []CheckRun{{SHA: "asked"}}, AskedSnapshot: []CheckRun{{SHA: "snap"}}}}
	for _, sha := range []string{"top", "base", "cursor", "above", "walked", "culprit", "revert", "probed", "failing", "asked", "snap"} {
		if !r.dependsOn(sha) {
			t.Errorf("the red does not keep %s", sha)
		}
	}
	if r.dependsOn("newer") || r.dependsOn("") {
		t.Error("the red keeps a commit it does not wait on")
	}
	var w *Watcher
	if w.KeepsBuild(t.Context(), nil, "top") {
		t.Error("a watcher that is off keeps a build")
	}
}
