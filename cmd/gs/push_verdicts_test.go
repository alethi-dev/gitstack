package main

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func TestReportVerdicts(t *testing.T) {
	yes, no := true, false
	rv := func(id, verdict string, provisional bool, ready *bool) reviewclient.ReviewSummary {
		return reviewclient.ReviewSummary{ReviewID: id, Status: "open", Verdict: verdict, Provisional: provisional, Ready: ready}
	}
	first := []reviewclient.ReviewSummary{
		rv("R12", "Approved", false, &yes),
		rv("R13", "Needs an LGTM", false, &yes),
		rv("R14", "Waiting on triage", true, &yes),
		rv("R15", "Waiting on triage", true, &no),
		{ReviewID: "R11", Status: "landed", Verdict: "Approved"},
	}
	settled := []reviewclient.ReviewSummary{
		rv("R12", "Approved", false, &yes),
		rv("R13", "Needs an LGTM", false, &yes),
		rv("R14", "Approved", false, &yes),
		rv("R15", "Waiting on triage", true, &no),
	}

	t.Run("returns at once", func(t *testing.T) {
		var buf bytes.Buffer
		calls := 0
		fetch := func(context.Context) ([]reviewclient.ReviewSummary, error) { calls++; return first, nil }
		if err := reportVerdicts(context.Background(), render.New(&buf, render.Options{Plain: true}), &buf, fetch, false); err != nil {
			t.Fatal(err)
		}
		want := "R12  approved\nR13  needs an LGTM\nR14  waiting on triage\nR15  draft\n"
		if buf.String() != want || calls != 1 {
			t.Fatalf("output (%d reads):\n%s\nwant:\n%s", calls, buf.String(), want)
		}
	})

	t.Run("wait prints what settles", func(t *testing.T) {
		old := pushVerdictPoll
		pushVerdictPoll = time.Millisecond
		t.Cleanup(func() { pushVerdictPoll = old })
		var buf bytes.Buffer
		reads := [][]reviewclient.ReviewSummary{first, first, settled}
		fetch := func(context.Context) ([]reviewclient.ReviewSummary, error) {
			next := reads[0]
			if len(reads) > 1 {
				reads = reads[1:]
			}
			return next, nil
		}
		if err := reportVerdicts(context.Background(), render.New(&buf, render.Options{Plain: true}), &buf, fetch, true); err != nil {
			t.Fatal(err)
		}
		want := "R12  approved\nR13  needs an LGTM\nR14  waiting on triage\nR15  draft\nR14  approved\n"
		if buf.String() != want {
			t.Fatalf("output:\n%s\nwant:\n%s", buf.String(), want)
		}
	})

	t.Run("a failed read prints nothing", func(t *testing.T) {
		var buf bytes.Buffer
		fetch := func(context.Context) ([]reviewclient.ReviewSummary, error) { return nil, errors.New("down") }
		if err := reportVerdicts(context.Background(), render.New(&buf, render.Options{Plain: true}), &buf, fetch, false); err != nil || buf.Len() != 0 {
			t.Fatalf("err %v, output %q", err, buf.String())
		}
	})
}
