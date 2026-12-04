package main

import (
	"strings"
	"testing"
)

const (
	shaOld  = "1111111111111111111111111111111111111111"
	shaProd = "2222222222222222222222222222222222222222"
	shaTip  = "3333333333333333333333333333333333333333"
	shaNew  = "4444444444444444444444444444444444444444"
)

func TestDecide(t *testing.T) {
	// base is the ordinary case: main's tip passed CI and production runs
	// an older main commit.
	base := Facts{
		Target: shaTip, MainTip: shaTip, TargetInMain: true, CIPassed: true,
		Prod: shaProd, ProdInRepo: true, ProdBehind: true,
	}
	tests := []struct {
		name   string
		f      Facts
		deploy bool
		// in is a fragment the reason must contain.
		in string
	}{
		{"newer than production", base, true, "deploying"},
		{"below the tip, newer than production", with(base, func(f *Facts) { f.MainTip = shaNew }), true, "deploying"},
		{"not in main", with(base, func(f *Facts) { f.TargetInMain = false }), false, "not in main's history"},
		{"not in main, rollback", with(base, func(f *Facts) { f.TargetInMain = false; f.Rollback = true }), false, "not in main's history"},
		{"CI did not pass", with(base, func(f *Facts) { f.CIPassed = false }), false, "no successful ci run"},
		{"CI did not pass, rollback", with(base, func(f *Facts) { f.CIPassed = false; f.Rollback = true }), false, "no successful ci run"},
		{"same as production", with(base, func(f *Facts) { f.Prod = shaTip }), false, "already runs"},
		{"same as production, rollback", with(base, func(f *Facts) { f.Prod = shaTip; f.Rollback = true }), true, "rollback requested"},
		{"older than production", with(base, func(f *Facts) { f.Target = shaOld; f.ProdBehind = false }), false, "not newer"},
		{"older than production, rollback", with(base, func(f *Facts) { f.Target = shaOld; f.ProdBehind = false; f.Rollback = true }), true, "rollback requested"},
		{"production outside the history", with(base, func(f *Facts) { f.ProdInRepo = false; f.ProdBehind = false }), false, "not newer"},
		{"production unknown", with(base, func(f *Facts) { f.Prod = ""; f.ProdInRepo = false; f.ProdBehind = false }), false, "no running production deployment"},
		{"production unknown, rollback", with(base, func(f *Facts) { f.Prod = ""; f.Rollback = true }), true, "no running deployment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(tt.f)
			if got.Deploy != tt.deploy {
				t.Fatalf("deploy = %v (%s), want %v", got.Deploy, got.Reason, tt.deploy)
			}
			if !strings.Contains(got.Reason, tt.in) {
				t.Fatalf("reason %q does not contain %q", got.Reason, tt.in)
			}
		})
	}
}

func with(f Facts, edit func(*Facts)) Facts {
	edit(&f)
	return f
}
