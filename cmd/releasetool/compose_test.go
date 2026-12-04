package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinCompose(t *testing.T) {
	s := Source{Release: "0.12.0", MinClient: "0.11.0", MinServer: "0.10.0"}
	in := []byte("services:\n  gitstack:\n    image: ${GITSTACK_IMAGE:-ghcr.io/alethi-dev/gitstack:latest}\n")
	got, err := PinCompose(in, "0.12.0", s)
	if err != nil {
		t.Fatal(err)
	}
	want := "services:\n  gitstack:\n    image: ${GITSTACK_IMAGE:-ghcr.io/alethi-dev/gitstack:0.12.0}\n"
	if string(got) != want {
		t.Fatalf("PinCompose = %q; want %q", got, want)
	}
	twice := append(append([]byte{}, in...), in...)
	for _, tc := range []struct {
		name, version string
		body          []byte
		want          string
	}{
		{"another version", "0.12.1", in, `Release = "0.12.0"`},
		{"not plain", "v0.12.0", in, "plain X.Y.Z"},
		{"no image line", "0.12.0", []byte("services: {}\n"), "names the image 0 times"},
		{"two image lines", "0.12.0", twice, "names the image 2 times"},
	} {
		if _, err := PinCompose(tc.body, tc.version, s); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: PinCompose = %v; want an error containing %q", tc.name, err, tc.want)
		}
	}
}

// compose pins the shipped compose.yaml itself, so the file a release
// attaches is the repo's with only its default image changed.
func TestRunComposePinsTheShippedFile(t *testing.T) {
	old := source
	t.Cleanup(func() { source = old })
	source = Source{Release: "0.12.0", MinClient: "0.11.0", MinServer: "0.11.0"}
	shipped, err := os.ReadFile("../../compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), ".release", "compose.yaml")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"compose", "-version", "0.12.0", "-in", "../../compose.yaml", "-out", out}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("compose = %d, stderr %q", code, stderr.String())
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(shipped), "gitstack:latest}", "gitstack:0.12.0}", 1)
	if string(body) != want || string(body) == string(shipped) {
		t.Fatalf("pinned compose.yaml differs from the shipped one by more than its image:\n%s", body)
	}
	if code := run([]string{"compose", "-version", "0.12.1", "-in", "../../compose.yaml", "-out", out}, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("compose for a version the source does not name = %d; want 1", code)
	}
	if code := run([]string{"compose", "-version", "0.12.0"}, nil, &stdout, &stderr); code != 2 {
		t.Fatalf("compose without -out = %d; want 2", code)
	}
}
