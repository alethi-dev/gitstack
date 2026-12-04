package usageping

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Recent reads the Errors and Activity groups and nothing else: the other
// groups' funcs, users and repos included, are never called.
func TestRecentReadsOnlyErrorsAndActivity(t *testing.T) {
	src := exampleSource()
	other := func(group string) {
		t.Errorf("Recent read the %s group", group)
	}
	src.InstanceID = func() string { other("instance id"); return "" }
	src.Users = func(context.Context) (int64, error) { other("users"); return 0, nil }
	src.Repos = func(context.Context) (int64, error) { other("repos"); return 0, nil }
	src.Clients = func(context.Context) (Clients, error) { other("clients"); return Clients{}, nil }
	src.Environment = func(context.Context) (Environment, error) { other("environment"); return Environment{}, nil }
	src.Upgrade = func(context.Context) (Upgrade, error) { other("upgrade"); return Upgrade{}, nil }

	r, err := src.Recent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantErrors := Errors{HTTP5xx: 2, EmailFailures: 1, JobErrors: map[string]int64{"storage-check-all": 1}}
	if r.Errors == nil || !reflect.DeepEqual(*r.Errors, wantErrors) {
		t.Errorf("errors = %+v; want %+v", r.Errors, wantErrors)
	}
	wantActivity := Activity{ActiveUsers: 3, Pushes: 41, ReviewsCreated: 12, ReviewsLanded: 9}
	if r.Activity == nil || *r.Activity != wantActivity {
		t.Errorf("activity = %+v; want %+v", r.Activity, wantActivity)
	}
}

// A group that fails is nil and its error comes back; the other group is
// still read.
func TestRecentKeepsTheGroupItCouldRead(t *testing.T) {
	src := exampleSource()
	src.Activity = func(context.Context) (Activity, error) { return Activity{}, errors.New("no review data") }
	r, err := src.Recent(t.Context())
	if err == nil || !strings.Contains(err.Error(), "activity: no review data") {
		t.Errorf("err = %v; want the activity group's error", err)
	}
	if r.Activity != nil || r.Errors == nil || r.Errors.HTTP5xx != 2 {
		t.Errorf("recent = %+v; want errors read, activity nil", r)
	}

	src.Errors = func(context.Context) (Errors, error) { return Errors{}, errors.New("db down") }
	r, err = src.Recent(t.Context())
	if err == nil || !strings.Contains(err.Error(), "errors: db down") || !strings.Contains(err.Error(), "activity: no review data") {
		t.Errorf("err = %v; want both groups' errors", err)
	}
	if r == nil || r.Errors != nil || r.Activity != nil {
		t.Errorf("recent = %+v; want both groups nil", r)
	}
}

// A source with neither func (a server wired without them) reads as two
// nil groups and no error.
func TestRecentWithNoFuncsIsEmpty(t *testing.T) {
	r, err := Source{}.Recent(t.Context())
	if err != nil || r == nil || r.Errors != nil || r.Activity != nil {
		t.Errorf("Recent = %+v, %v; want empty groups, no error", r, err)
	}
}
