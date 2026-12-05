package policy

import (
	"fmt"
	"strconv"
	"strings"
)

// renderHeader opens every policy.toml the server writes. ASCII only: it
// lands in the repo and in review diffs.
const renderHeader = `# Landing settings. What a review needs before it lands is in
# .gitstack/policy.star. Changes land through a review a repo owner approves.
`

// Kept is what a rewrite of policy.toml keeps, which Render writes back as
// it was read.
type Kept struct {
	// ChecksEnabled is the [checks] enabled key, nil to leave it out
	// (File.ChecksEnabledKey).
	ChecksEnabled *bool
	// Dispatch is [checks] dispatch; "" leaves it out.
	Dispatch string
	// PruneKeep are the [prune] keep globs; none writes no [prune] table.
	PruneKeep []string
	// GitHubManaged are the [mirror] github_managed globs.
	GitHubManaged []string
	// PullRequests is [mirror] pull_requests; "" leaves the key out.
	PullRequests PullRequests
	// OnRed is [landing] on_red; "" writes no [landing] table.
	OnRed OnRed
	// Vouch is the [vouch] table; nil writes none. Its require is always
	// written, so the gate reads the same whether or not the source set it.
	Vouch *Vouch
	// RequireFixes is [issues] require_fixes; false writes no [issues]
	// table.
	RequireFixes bool
}

// Render writes a policy.toml holding what kept has: [checks] with its
// enabled key and dispatch, [prune] when it has keep globs, [mirror] when
// it has github_managed globs or pull_requests, [landing] when on_red is
// set, [vouch] when it is set and [issues] when require_fixes is. The
// result always parses strictly (parsePolicy) back to the same settings.
func Render(kept Kept) []byte {
	var b strings.Builder
	b.WriteString(renderHeader)
	if kept.ChecksEnabled != nil || kept.Dispatch != "" {
		b.WriteString("\n[checks]\n")
		if kept.ChecksEnabled != nil {
			b.WriteString("enabled = " + strconv.FormatBool(*kept.ChecksEnabled) + "\n")
		}
		if kept.Dispatch != "" {
			b.WriteString("dispatch = " + tomlString(kept.Dispatch) + "\n")
		}
	}
	renderKept(&b, kept)
	return []byte(b.String())
}

// renderKept writes the tables besides [checks]: [prune], [mirror],
// [landing], [vouch] and [issues], each only when kept has it.
func renderKept(b *strings.Builder, kept Kept) {
	if len(kept.PruneKeep) > 0 {
		b.WriteString("\n[prune]\n")
		b.WriteString("keep = " + tomlArray(kept.PruneKeep) + "\n")
	}
	if len(kept.GitHubManaged) > 0 || kept.PullRequests != "" {
		b.WriteString("\n[mirror]\n")
		if len(kept.GitHubManaged) > 0 {
			b.WriteString("github_managed = " + tomlArray(kept.GitHubManaged) + "\n")
		}
		if kept.PullRequests != "" {
			b.WriteString("pull_requests = " + tomlString(string(kept.PullRequests)) + "\n")
		}
	}
	if kept.OnRed != "" {
		b.WriteString("\n[landing]\n")
		b.WriteString("on_red = " + tomlString(string(kept.OnRed)) + "\n")
	}
	if v := kept.Vouch; v != nil {
		b.WriteString("\n[vouch]\n")
		b.WriteString("require = " + tomlArray(v.Require) + "\n")
		if v.File != "" {
			b.WriteString("file = " + tomlString(v.File) + "\n")
		}
		if v.Request != "" {
			b.WriteString("request = " + tomlString(v.Request) + "\n")
		}
		if len(v.DenounceFrom) > 0 {
			b.WriteString("denounce_from = " + tomlArray(v.DenounceFrom) + "\n")
		}
	}
	if kept.RequireFixes {
		b.WriteString("\n[issues]\n")
		b.WriteString("require_fixes = true\n")
	}
}

// tomlArray renders ss as a one-line TOML array of basic strings.
func tomlArray(ss []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range ss {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(tomlString(s))
	}
	b.WriteByte(']')
	return b.String()
}

// tomlString quotes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
