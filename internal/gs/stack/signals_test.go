package stack

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func intp(n int) *int { return &n }

func TestReviewSignalsBothReported(t *testing.T) {
	lgtms, open, warns := reviewSignals(reviewclient.ReviewSummary{LGTMCount: intp(2), OpenThreads: intp(1)}, "R2")
	if len(warns) != 0 {
		t.Fatalf("warnings on a complete summary: %v", warns)
	}
	if lgtms.Unknown() || lgtms.Value() != 2 {
		t.Errorf("lgtms = %+v; want fetched 2", lgtms)
	}
	if open.Unknown() || open.Value() != 1 {
		t.Errorf("open threads = %+v; want fetched 1", open)
	}
}

func TestReviewSignalsMissingLGTMIsUnknown(t *testing.T) {
	lgtms, open, warns := reviewSignals(reviewclient.ReviewSummary{OpenThreads: intp(0)}, "R2")
	if !lgtms.Unknown() {
		t.Errorf("absent lgtm count produced a value: %+v", lgtms)
	}
	if open.Unknown() || open.Value() != 0 {
		t.Errorf("thread count should still be a reported 0; got %+v", open)
	}
	if len(warns) != 1 {
		t.Fatalf("warnings = %v; want exactly one", warns)
	}
	if !strings.Contains(warns[0], "R2") || !strings.Contains(warns[0], "LGTM") {
		t.Errorf("warning should name the review and the signal; got %q", warns[0])
	}
	if strings.Contains(warns[0], "thread") {
		t.Errorf("warning should not blame the signal that arrived; got %q", warns[0])
	}
}

func TestReviewSignalsMissingThreadsIsUnknown(t *testing.T) {
	lgtms, open, warns := reviewSignals(reviewclient.ReviewSummary{LGTMCount: intp(1)}, "R7")
	if lgtms.Unknown() || lgtms.Value() != 1 {
		t.Errorf("lgtms = %+v; want fetched 1", lgtms)
	}
	if !open.Unknown() {
		t.Errorf("absent thread count produced a value: %+v", open)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "R7") || !strings.Contains(warns[0], "thread") {
		t.Fatalf("warnings = %v; want one naming R7 and the thread count", warns)
	}
}

// An old server sends neither field. One warning, not two, and no counts.
func TestReviewSignalsNothingReported(t *testing.T) {
	lgtms, open, warns := reviewSignals(reviewclient.ReviewSummary{}, "R1")
	if !lgtms.Unknown() || !open.Unknown() {
		t.Fatalf("both counts should be unknown; got %+v %+v", lgtms, open)
	}
	if len(warns) != 1 {
		t.Fatalf("warnings = %v; want a single line for the review", warns)
	}
	if !strings.Contains(warns[0], "R1") {
		t.Errorf("warning should name the review; got %q", warns[0])
	}
}

// TestReportedZeroRendersAsZero is the discriminating case: a review that
// genuinely has no LGTMs and no open threads must render exactly as before,
// derive its confident tag, and emit 0 (not null) in JSON.
func TestReportedZeroRendersAsZero(t *testing.T) {
	lgtms, open, warns := reviewSignals(reviewclient.ReviewSummary{LGTMCount: intp(0), OpenThreads: intp(0)}, "R1")
	if len(warns) != 0 {
		t.Fatalf("a reported pair of zeros warned: %v", warns)
	}
	if lgtms.Unknown() || open.Unknown() {
		t.Fatalf("a reported zero must not be unknown; got %+v %+v", lgtms, open)
	}

	tag := deriveTag(signals{ServerStatus: "open", OpenThreads: open, LGTMs: lgtms})
	if tag != "review" {
		t.Errorf("tag = %q; want review", tag)
	}

	row := reviewRow{ID: "R1", Title: "user model", Tag: tag, Patch: 1, LGTMCount: lgtms, OpenThreads: open}
	out := renderStack(plain(), view{Branch: "feat", HeadReviewID: "R1", Reviews: []reviewRow{row}})
	if strings.Contains(out, "?") {
		t.Errorf("reported zeros should not render an unknown marker: %q", out)
	}

	var buf bytes.Buffer
	rd := render.New(&buf, render.Options{JSON: true})
	if err := emit(rd, view{Branch: "feat", HeadReviewID: "R1", Reviews: []reviewRow{row}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"lgtm":0`) || !strings.Contains(buf.String(), `"open_threads":0`) {
		t.Errorf("reported zeros should encode as 0; got %s", buf.String())
	}
}

func TestRenderUnknownSignalsShowQuestionMarks(t *testing.T) {
	v := view{
		Branch:       "feat",
		HeadReviewID: "R2",
		Reviews: []reviewRow{
			{ID: "R2", Title: "endpoint", Tag: unknownTag, Patch: 1, LGTMCount: unknownCount, OpenThreads: fetched(0)},
			{ID: "R1", Title: "model", Tag: unknownTag, Patch: 1, LGTMCount: fetched(1), OpenThreads: unknownCount},
		},
		Warnings: []string{
			"R2: the server did not report the LGTM count",
			"R1: the server did not report the open thread count",
		},
	}
	out := renderStack(plain(), v)
	if !strings.Contains(out, "LGTM ?") {
		t.Errorf("unknown lgtm count should render as ?; got:\n%s", out)
	}
	if !strings.Contains(out, "threads ?") {
		t.Errorf("unknown thread count should render as ?; got:\n%s", out)
	}
	if strings.Contains(out, "LGTM 0") || strings.Contains(out, "0 threads") {
		t.Errorf("unknown counts must never render as a zero; got:\n%s", out)
	}
	for _, w := range v.Warnings {
		if !strings.Contains(out, w) {
			t.Errorf("missing warning %q in:\n%s", w, out)
		}
	}
	if !strings.Contains(out, "unknown counts are never zero") {
		t.Errorf("want a line tying the ? markers to the failures; got:\n%s", out)
	}
	if !strings.Contains(out, unknownTag) {
		t.Errorf("want the unknown state word on the degraded rows; got:\n%s", out)
	}
}

func TestRenderWithoutWarningsHasNoWarningFooter(t *testing.T) {
	v := view{
		Branch:       "feat",
		HeadReviewID: "R1",
		Reviews:      []reviewRow{{ID: "R1", Title: "model", Tag: "approved", Patch: 1, LGTMCount: fetched(1), OpenThreads: fetched(0)}},
	}
	if out := renderStack(plain(), v); strings.Contains(out, "unknown counts are never zero") {
		t.Errorf("clean view rendered a warning footer:\n%s", out)
	}
}

// TestChecksStateOutranksUnknownMarkers pins the metric column's precedence:
// a checks state is more actionable than a "?" on a row that is already
// stamped unknown and named in a warning line, so it keeps the column and no
// marker is rendered at all.
func TestChecksStateOutranksUnknownMarkers(t *testing.T) {
	warning := "R1: the server did not report LGTM or open thread counts"
	v := view{
		Branch:       "feat",
		HeadReviewID: "R1",
		Reviews: []reviewRow{{
			ID: "R1", Tag: unknownTag, Patch: 1, ChecksState: "missing",
			LGTMCount: unknownCount, OpenThreads: unknownCount,
		}},
		Warnings: []string{warning},
	}
	out := renderStack(plain(), v)
	if !strings.Contains(out, "checks missing") {
		t.Errorf("checks state should keep the metric column; got:\n%s", out)
	}
	if !strings.Contains(out, unknownTag) {
		t.Errorf("want the unknown state word on the row; got:\n%s", out)
	}
	if !strings.Contains(out, warning) {
		t.Errorf("want the warning naming the missing signals; got:\n%s", out)
	}
	if strings.Contains(out, "?") {
		t.Errorf("no ? should render when a checks state wins the column; got:\n%s", out)
	}
}

// TestEmitJSONNullsUnknownCounts pins the machine-readable contract: an
// unfetched count is null, never a fabricated 0, and the failures are listed
// so a script can notice without parsing the human text. The warnings must
// stay inside the JSON document.
func TestEmitJSONNullsUnknownCounts(t *testing.T) {
	var buf bytes.Buffer
	rd := render.New(&buf, render.Options{JSON: true})
	v := view{
		Branch:       "feat",
		HeadReviewID: "R1",
		Reviews: []reviewRow{
			{ID: "R1", Title: "model", Tag: unknownTag, Patch: 2, LGTMCount: unknownCount, OpenThreads: fetched(0)},
		},
		Warnings: []string{"R1: the server did not report the LGTM count"},
	}
	if err := emit(rd, v); err != nil {
		t.Fatal(err)
	}

	var got struct {
		Reviews []struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			LGTMCount   *int   `json:"lgtm"`
			OpenThreads *int   `json:"open_threads"`
		} `json:"reviews"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("output is not a single JSON document (%v): %s", err, buf.String())
	}
	if len(got.Reviews) != 1 {
		t.Fatalf("reviews = %+v", got.Reviews)
	}
	if got.Reviews[0].LGTMCount != nil {
		t.Errorf("unknown lgtm encoded as %d; want null", *got.Reviews[0].LGTMCount)
	}
	if got.Reviews[0].OpenThreads == nil || *got.Reviews[0].OpenThreads != 0 {
		t.Errorf("fetched zero thread count = %v; want 0", got.Reviews[0].OpenThreads)
	}
	if got.Reviews[0].State != unknownTag {
		t.Errorf("state = %q; want %q", got.Reviews[0].State, unknownTag)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "R1") {
		t.Errorf("warnings = %v; want the failure listed", got.Warnings)
	}
}

func TestEmitJSONOmitsWarningsWhenClean(t *testing.T) {
	var buf bytes.Buffer
	rd := render.New(&buf, render.Options{JSON: true})
	v := view{Branch: "feat", HeadReviewID: "R1", Reviews: []reviewRow{
		{ID: "R1", Title: "model", Tag: "approved", Patch: 1, LGTMCount: fetched(1), OpenThreads: fetched(0)},
	}}
	if err := emit(rd, v); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "warnings") {
		t.Errorf("clean view emitted a warnings key: %s", buf.String())
	}
}

// TestNextHintSuppressedWhenSignalsUnknown: submitting R2 would land R1 with
// it, and R1's signals never arrived, so the view must not suggest it.
func TestNextHintSuppressedWhenSignalsUnknown(t *testing.T) {
	rows := []reviewRow{
		{ID: "R2", Tag: "approved", ChecksState: "success", LGTMCount: fetched(1), OpenThreads: fetched(0)},
		{ID: "R1", Tag: unknownTag, ChecksState: "success", LGTMCount: unknownCount, OpenThreads: unknownCount},
	}
	if got := computeNextHint(rows, false, false); strings.HasPrefix(got, "gs submit") {
		t.Fatalf("next hint = %q; want no submit suggestion above an unknown review", got)
	}
}

// A review whose own signals failed is never itself a submit candidate.
func TestNextHintSkipsUnknownCandidate(t *testing.T) {
	rows := []reviewRow{
		{ID: "R1", Tag: unknownTag, ChecksState: "success", LGTMCount: unknownCount, OpenThreads: fetched(0)},
	}
	if got := computeNextHint(rows, false, false); got != "" {
		t.Fatalf("next hint = %q; want none", got)
	}
}

// Local pending state is computed without the server, so it still produces a
// hint even when every signal fetch failed.
func TestNextHintStillPushesWhenPendingAndUnknown(t *testing.T) {
	rows := []reviewRow{{ID: "R1", Tag: "draft", LGTMCount: unknownCount, OpenThreads: unknownCount}}
	if got := computeNextHint(rows, true, false); got != "gs push" {
		t.Fatalf("next hint = %q; want gs push", got)
	}
}
