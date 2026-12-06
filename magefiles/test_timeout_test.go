//go:build mage

package main

import (
	"reflect"
	"testing"
	"time"
)

func TestTestTimeoutArgs(t *testing.T) {
	t.Setenv(testTimeoutEnv, "")
	for _, tc := range []struct {
		name string
		env  string
		args []string
		want []string
	}{
		{"default", "", nil, []string{"-timeout", "5m0s"}},
		{"env overrides", "12m", nil, []string{"-timeout", "12m"}},
		{"env 0 turns it off", "0", nil, []string{"-timeout", "0"}},
		{"caller's flag wins", "12m", []string{"./x", "-timeout", "1m"}, nil},
		{"caller's flag with =", "", []string{"--timeout=1m"}, nil},
		{"a package named timeout is not the flag", "", []string{"./timeout"}, []string{"-timeout", "5m0s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(testTimeoutEnv, tc.env)
			got, err := testTimeoutArgs(5*time.Minute, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("testTimeoutArgs(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
	t.Setenv(testTimeoutEnv, "soon")
	if _, err := testTimeoutArgs(time.Minute, nil); err == nil {
		t.Error("a bad duration was accepted")
	}
}

func TestHasTestFlag(t *testing.T) {
	args := []string{"-run", "TestX", "run", "--count=1"}
	for name, want := range map[string]bool{"run": true, "count": true, "timeout": false, "TestX": false} {
		if got := hasTestFlag(args, name); got != want {
			t.Errorf("hasTestFlag(%q) = %v, want %v", name, got, want)
		}
	}
}
