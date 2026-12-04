package store

import (
	"testing"
	"time"
)

func TestReviewUpdatedAt(t *testing.T) {
	r := &Review{CreatedAt: "2026-05-01T10:00:00Z", Patchsets: []Patchset{
		{Num: 1, CreatedAt: "2026-05-01T10:00:00Z"},
		{Num: 2, CreatedAt: "2026-05-03T09:00:00Z"},
	}}
	if got := r.UpdatedAt(); got != "2026-05-03T09:00:00Z" {
		t.Errorf("open: UpdatedAt = %q, want the newest patchset", got)
	}
	r.Status, r.LandedAt = StatusLanded, "2026-05-04T12:30:00Z"
	if got := r.UpdatedAt(); got != "2026-05-04T12:30:00Z" {
		t.Errorf("landed: UpdatedAt = %q, want the land", got)
	}
	if got := (&Review{CreatedAt: "yesterday"}).UpdatedAt(); got != "yesterday" {
		t.Errorf("undated: UpdatedAt = %q, want CreatedAt as is", got)
	}

}

func TestReviewActivityAt(t *testing.T) {
	r := &Review{CreatedAt: "2026-05-01T10:00:00Z", Patchsets: []Patchset{{Num: 1, CreatedAt: "2026-05-02T10:00:00Z"}}}
	if got := r.ActivityAt(time.Time{}); got != "2026-05-02T10:00:00Z" {
		t.Errorf("no ops, no edits: ActivityAt = %q, want UpdatedAt", got)
	}
	// An op newer than the record: its time, in UTC to the second.
	op := time.Date(2026, 5, 3, 12, 0, 0, 0, time.FixedZone("x", 3600))
	if got := r.ActivityAt(op); got != "2026-05-03T11:00:00Z" {
		t.Errorf("newer op: ActivityAt = %q", got)
	}
	// An edit newer than both wins; UpdatedAt does not move.
	r.MarkEdited(time.Date(2026, 5, 4, 8, 0, 0, 0, time.UTC))
	if got := r.ActivityAt(op); got != "2026-05-04T08:00:00Z" {
		t.Errorf("edited: ActivityAt = %q, want the edit", got)
	}
	if got := r.UpdatedAt(); got != "2026-05-02T10:00:00Z" {
		t.Errorf("edited: UpdatedAt = %q moved", got)
	}
	// An older op leaves it.
	if got := r.ActivityAt(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)); got != "2026-05-04T08:00:00Z" {
		t.Errorf("older op: ActivityAt = %q", got)
	}
	if got := (&Review{CreatedAt: "yesterday"}).ActivityAt(time.Time{}); got != "yesterday" {
		t.Errorf("undated: ActivityAt = %q, want CreatedAt as is", got)
	}
}

func TestOpTime(t *testing.T) {
	for s, ok := range map[string]bool{
		"2026-10-20T10:00:00Z":      true,
		"2026-10-20T10:00:00.5Z":    false,
		"2026-10-20T10:00:00+00:00": false,
		"2026-13-20T10:00:00Z":      false,
		"":                          false,
	} {
		if _, got := OpTime(s); got != ok {
			t.Errorf("OpTime(%q) ok = %v, want %v", s, got, ok)
		}
	}
}

func TestStackIDs(t *testing.T) {
	rev := func(id, branch, created, status, closed string) *Review {
		r := &Review{ReviewID: id, BranchName: branch, CreatedAt: created, Status: status}
		switch status {
		case StatusLanded:
			r.LandedAt = closed
		case StatusAbandoned:
			r.AbandonedAt = closed
		}
		return r
	}
	revs := []*Review{
		// feat: a stack that landed bottom first (R1 then R2), with R3
		// added while R2 was still open.
		rev("R1", "feat", "2026-05-01T10:00:00Z", StatusLanded, "2026-05-02T10:00:00Z"),
		rev("R2", "feat", "2026-05-01T10:01:00Z", StatusLanded, "2026-05-04T10:00:00Z"),
		rev("R3", "feat", "2026-05-03T10:00:00Z", StatusOpen, ""),
		// R10 is on feat again after the whole stack closed: a new stack,
		// and R11 joins it.
		rev("R10", "feat", "2026-05-05T10:00:00Z", StatusOpen, ""),
		// other: R4 abandoned, and R5 created the same second it closed
		// (gs autostack --reset abandons, then carves anew).
		rev("R4", "other", "2026-05-01T10:00:00Z", StatusAbandoned, "2026-05-06T10:00:00Z"),
		rev("R5", "other", "2026-05-06T10:00:00Z", StatusOpen, ""),
		// R6 has no dated creation: it joins the stack before it.
		rev("R6", "other", "", StatusOpen, ""),
		rev("R7", "solo", "2026-05-01T10:00:00Z", StatusOpen, ""),
	}
	// R3 open keeps feat's first stack open, so R10 joins it after all.
	got := StackIDs(revs)
	want := map[string]string{"R1": "R1", "R2": "R1", "R3": "R1", "R10": "R1",
		"R4": "R4", "R5": "R5", "R6": "R5", "R7": "R7"}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("stack of %s = %q, want %q (all: %v)", id, got[id], w, got)
		}
	}

	// Once R3 lands before R10 is created, R10 opens a stack of its own,
	// and no earlier review's stack moves.
	revs[2] = rev("R3", "feat", "2026-05-03T10:00:00Z", StatusLanded, "2026-05-04T11:00:00Z")
	revs = append(revs, rev("R11", "feat", "2026-05-05T11:00:00Z", StatusOpen, ""))
	got = StackIDs(revs)
	want["R10"], want["R11"] = "R10", "R10"
	for id, w := range want {
		if got[id] != w {
			t.Errorf("after R3 landed: stack of %s = %q, want %q", id, got[id], w)
		}
	}
}
