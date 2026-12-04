package skill

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

// An installed skill carries one stamp line after its frontmatter recording
// the gs version that wrote it and the SHA-256 of the embedded content it was
// written from. The stamp tells gs whether an installed copy is behind the
// running binary (hash differs from ContentHash) and whether someone edited
// it since (the file minus the stamp no longer hashes to the stamped value).
// Staleness keys off the hash; whether a refresh may replace the copy keys
// off the version (see MaybeRefresh).
var stampRE = regexp.MustCompile(`(?m)^<!-- gs-skill: version=(\S+) sha256=([0-9a-f]{64}) -->\n`)

// ContentHash is the SHA-256 of the embedded skill.
func ContentHash() string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// Stamped returns the embedded skill with a stamp for version inserted right
// after the frontmatter (or first, when there is none).
func Stamped(version string) []byte {
	line := fmt.Sprintf("<!-- gs-skill: version=%s sha256=%s -->\n", version, ContentHash())
	at := frontmatterEnd(content)
	out := make([]byte, 0, len(content)+len(line))
	out = append(out, content[:at]...)
	out = append(out, line...)
	return append(out, content[at:]...)
}

// Installed describes an installed skill file.
type Installed struct {
	// Stamped is false for a file gs did not stamp (installed before stamps,
	// or not written by gs at all).
	Stamped bool
	// Version is the gs version that wrote the file ("" when unstamped).
	Version string
	// Current is true when the file holds the running binary's skill.
	Current bool
	// Edited is true when the file changed after gs wrote it. Unstamped
	// files count as edited unless they match the embedded skill exactly.
	Edited bool
}

// Inspect reads an installed skill's stamp.
func Inspect(data []byte) Installed {
	m := stampRE.FindSubmatchIndex(data)
	if m == nil {
		same := bytes.Equal(data, content)
		return Installed{Current: same, Edited: !same}
	}
	version := string(data[m[2]:m[3]])
	stamped := string(data[m[4]:m[5]])
	body := append(append([]byte{}, data[:m[0]]...), data[m[1]:]...)
	sum := sha256.Sum256(body)
	return Installed{
		Stamped: true,
		Version: version,
		Current: stamped == ContentHash(),
		Edited:  hex.EncodeToString(sum[:]) != stamped,
	}
}

// frontmatterEnd returns the offset just past a leading "---" frontmatter
// block, or 0 when the content has none.
func frontmatterEnd(b []byte) int {
	if !bytes.HasPrefix(b, []byte("---\n")) {
		return 0
	}
	i := bytes.Index(b[4:], []byte("\n---\n"))
	if i < 0 {
		return 0
	}
	return 4 + i + len("\n---\n")
}
