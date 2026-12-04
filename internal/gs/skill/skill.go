// Package skill embeds the GitStack agent skill and exposes it to the gs CLI.
//
// The embedded gitstack.md is the source of truth for the skill content; the
// canonical copy that lives in an agent's skills directory is produced from it
// by `gs skill install`.
package skill

import _ "embed"

//go:embed gitstack.md
var content []byte

// Name is the skill's canonical name. It matches the frontmatter `name:` field
// in gitstack.md and is used as the directory segment when installing into a
// skills directory (e.g. <dir>/gitstack/SKILL.md).
const Name = "gitstack"

// Content returns the embedded SKILL.md, frontmatter included.
func Content() []byte { return content }
