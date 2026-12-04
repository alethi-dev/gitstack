package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// skip-push's report says what the branch owes and what is (or would be)
// written, and how to write it after a dry run.
func TestRenderSkipPush(t *testing.T) {
	const (
		manifest = "1111111111111111111111111111111111111111"
		recorded = "2222222222222222222222222222222222222222"
		from     = "3333333333333333333333333333333333333333"
		to       = "4444444444444444444444444444444444444444"
	)
	plan := &adminclient.SkipPushReport{Repo: "acme/site", SkipPushReport: gitserver.SkipPushReport{
		Branch: "feat", Manifest: manifest, Recorded: recorded, Failures: 3, LastError: "manifest unreadable", DryRun: true,
		Patchsets: []gitserver.SkippedPatchset{
			{ReviewID: "R2", Num: 2, Kind: "force_push", FromTip: from, ToTip: to},
			{ReviewID: "R3", Num: 1, Kind: "initial", ToTip: to, Created: true},
			{ReviewID: "R4", ToTip: to, FromTip: from, Unreadable: "tree(tip): bad object"},
		},
	}}
	var b bytes.Buffer
	renderSkipPush(&b, plan, "acme/site")
	want := "acme/site feat: manifest 1111111; the records reflect 2222222\n" +
		"catch-up failed 3 times in a row; last error: manifest unreadable\n" +
		"would write 2 patchsets, by the system user:\n" +
		"  R2 patchset 2 force_push: 3333333 to 4444444 (resets LGTMs)\n" +
		"  R3 patchset 1 initial: no patchset to 4444444 (new record)\n" +
		"no patchset for 1 reviews git cannot read; landing them is refused until they are pushed again:\n" +
		"  R4 at 4444444: tree(tip): bad object\n" +
		"nothing written: re-run with --yes acme/site to record\n"
	if b.String() != want {
		t.Errorf("dry run:\n%s\nwant:\n%s", b.String(), want)
	}

	plan.DryRun, plan.Written = false, true
	b.Reset()
	renderSkipPush(&b, plan, "acme/site")
	if out := b.String(); !strings.Contains(out, "writes 2 patchsets") || !strings.HasSuffix(out, "recorded; the branch's pushes are accepted again\n") {
		t.Errorf("written:\n%s", out)
	}
	if strings.ContainsRune(b.String(), '—') {
		t.Error("the report has an em dash")
	}
}
