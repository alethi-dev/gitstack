package gshttp

import (
	"bytes"
	"net/url"
	"os"
	"testing"
)

// The moved notice prints once per old name, with the command that points
// a clone at the new one.
func TestNoteRepoMoved(t *testing.T) {
	var buf bytes.Buffer
	movedOut = &buf
	t.Cleanup(func() { movedOut = os.Stderr })
	u, _ := url.Parse("https://gitstack.example/api/v1/repos/acme/web/reviews?status=open")
	noteRepoMoved(u, "acme/web-archive")
	noteRepoMoved(u, "acme/web-archive")
	want := "gs: acme/web is now acme/web-archive\n  next: gs remote set-url origin https://gitstack.example/acme/web-archive.git\n"
	if buf.String() != want {
		t.Fatalf("notice = %q; want %q", buf.String(), want)
	}
	buf.Reset()
	other, _ := url.Parse("https://gitstack.example/healthz")
	noteRepoMoved(other, "acme/x")
	if buf.Len() != 0 {
		t.Fatalf("a non-repo URL printed %q", buf.String())
	}
}
