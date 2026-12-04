package serverstate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"https://gitstack.sh":               "https://gitstack.sh",
		"https://GitStack.sh/":              "https://gitstack.sh",
		"https://gitstack.sh/api/v1/me?x=1": "https://gitstack.sh",
		"https://gitstack.sh:443/api":       "https://gitstack.sh",
		"http://127.0.0.1:24680/api/v1":     "http://127.0.0.1:24680",
		"http://[::1]:8080/":                "http://[::1]:8080",
		"":                                  "",
		"gitstack.sh":                       "",
	} {
		if got := Key(in); got != want {
			t.Errorf("Key(%q) = %q; want %q", in, got, want)
		}
	}
}

// Entries are kept per server, survive a reload, and an update that
// changes nothing does not write.
func TestUpdateKeepsServersApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gs", FileName)
	Update(path, "https://gitstack.sh/api/v1/me", func(e *Entry) { e.LatestClient = "0.12.0" })
	Update(path, "https://git.example.com", func(e *Entry) { e.LatestClient = "0.11.2" })
	if got := Get(path, "https://gitstack.sh").LatestClient; got != "0.12.0" {
		t.Errorf("hosted latest = %q; want 0.12.0", got)
	}
	if got := Get(path, "https://git.example.com/").LatestClient; got != "0.11.2" {
		t.Errorf("self-host latest = %q; want 0.11.2", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v; want 0600", info.Mode().Perm())
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Get(path, "https://gitstack.sh"); got != (Entry{}) {
		t.Errorf("malformed file read as %+v; want empty", got)
	}
	Update(path, "https://gitstack.sh", func(*Entry) {})
	if data, _ := os.ReadFile(path); string(data) != "not json" {
		t.Errorf("a no-op update rewrote the file: %q", data)
	}
}
