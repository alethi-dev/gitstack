// Package serverstate is what gs remembers about each server it has talked
// to, in ~/.config/gs/servers.json, keyed by the server's origin
// (Key). It holds the server's own version, which gs's floor on the
// server reads (internal/gs/serverfloor), and the newest gs release the
// server advertised, which the update nudge reads, so a user with profiles
// on two servers is only ever nudged toward what the server in use
// supports.
//
// The file is a cache: a missing, unreadable or malformed file reads as
// empty, and a failed write is dropped. Two gs processes writing at once
// can lose one update, which the next response rewrites.
package serverstate

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// FileName is the file's name in the gs config folder.
const FileName = "servers.json"

// Entry is what gs last learned from one server.
type Entry struct {
	// Version is the server's own version (X-GS-Server-Version) when gs
	// last heard from it, and SeenAt when that was. The floor check
	// (internal/gs/serverfloor) trusts it for an hour.
	Version string    `json:"version,omitempty"`
	SeenAt  time.Time `json:"seen_at,omitempty"`
	// LatestClient is the newest gs release the server advertised
	// (X-GS-Latest-Client-Version), validated by the transport.
	LatestClient string `json:"latest_client,omitempty"`
}

type file struct {
	Servers map[string]Entry `json:"servers"`
}

// Key is the origin of a server URL, the file's key: the lowercased
// scheme and host, with the port only when it is not the scheme's default.
// The profile's server ("https://gitstack.sh/") and a request to it
// ("https://gitstack.sh/api/v1/me") share a key. A URL with no host keys
// as "".
func Key(serverURL string) string {
	u, err := url.Parse(strings.TrimSpace(serverURL))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		return scheme + "://" + host
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + ":" + port
}

// DefaultPath is ~/.config/gs/servers.json, or "" when the home folder
// cannot be found (every read is then empty and every write dropped).
func DefaultPath() string {
	dir, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, FileName)
}

// Get is the entry for the server at serverURL in the file at path.
func Get(path, serverURL string) Entry {
	return load(path)[Key(serverURL)]
}

// Update applies fn to the entry for the server at serverURL and writes
// the file when the entry changed. Best-effort: errors are dropped.
func Update(path, serverURL string, fn func(*Entry)) {
	key := Key(serverURL)
	if path == "" || key == "" {
		return
	}
	servers := load(path)
	before := servers[key]
	after := before
	fn(&after)
	if after == before {
		return
	}
	if after == (Entry{}) {
		delete(servers, key)
	} else {
		servers[key] = after
	}
	save(path, servers)
}

func load(path string) map[string]Entry {
	var f file
	if path != "" {
		if data, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(data, &f)
		}
	}
	if f.Servers == nil {
		f.Servers = map[string]Entry{}
	}
	return f.Servers
}

// save writes the file through a temp file and a rename, so a reader never
// sees half of it.
func save(path string, servers map[string]Entry) {
	data, err := json.MarshalIndent(file{Servers: servers}, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".servers-*.json")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(tmp.Name(), 0o600) != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
	}
}
