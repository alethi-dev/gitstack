//go:build mage

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestStateRoundTrip(t *testing.T) {
	f := filepath.Join(t.TempDir(), "state.json")
	in := State{
		Port: 18481, Repo: "sandbox", Branch: "feature-sandbox-stack",
		ServerPID: 4242, UIURL: "http://127.0.0.1:18481",
		Users: []UserInfo{{Handle: "dev", Role: "owner"}, {Handle: "bob", Role: "writer"}},
	}
	if err := writeState(f, in); err != nil {
		t.Fatal(err)
	}
	out, err := readState(f)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round-trip mismatch:\n in=%+v\nout=%+v", in, out)
	}
}

func TestReadStateMissing(t *testing.T) {
	_, err := readState(filepath.Join(t.TempDir(), "nope.json"))
	if !os.IsNotExist(err) {
		t.Errorf("err = %v; want os.IsNotExist", err)
	}
}
