package policy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// renderHeader opens every policy.toml the server writes. ASCII only: it
// lands in the repo and in review diffs.
const renderHeader = `# Landing policy: what a review needs before it lands.
# Changes land through a review a repo owner approves.
`

// Kept is the part of policy.toml the settings form does not edit, which
// Render writes back as it was read.
type Kept struct {
	// CLA is the top-level cla key; "" leaves it out.
	CLA string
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
	// BesideScript: the repo has a .gitstack/policy.star, which replaces
	// min_lgtms, [[approvals.rules]], require_requested_reviewers, cla and
	// [checks] required (scriptConflicts). Render then writes [approvals]
	// with owners_bypass alone, no rules and no cla key, and a [checks]
	// table with only ChecksEnabled and dispatch, so the file stays valid
	// beside the script.
	BesideScript bool
	// ChecksEnabled is the [checks] enabled key written beside a script,
	// nil to leave it out (File.ChecksEnabledKey).
	ChecksEnabled *bool
}

// Render writes a policy.toml holding kept's cla key when it is set, then a,
// every key explicit, followed by
// one [[approvals.rules]] table per rule in order; when checks is
// not nil, a [checks] table with enabled set explicitly, required
// trimmed, deduplicated, and sorted, and dispatch when it is set; then the
// tables kept says to keep: [prune] when it has keep globs, [mirror] when it
// has github_managed globs or pull_requests, [landing] when on_red is
// set, and [vouch] when it is set. The result always parses strictly (parsePolicy) back to the same
// rules. Beside a script (Kept.BesideScript) it leaves out what the script
// replaces.
func Render(a Approvals, rules []ApprovalRule, checks *checkpolicy.Policy, kept Kept) []byte {
	if kept.BesideScript {
		return renderBesideScript(a, checks, kept)
	}
	var b strings.Builder
	b.WriteString(renderHeader)
	if kept.CLA != "" {
		// A top-level key, so it comes before the first table.
		b.WriteString("\ncla = " + tomlString(kept.CLA) + "\n")
	}
	if checks != nil {
		c := NormalizeChecks(*checks)
		b.WriteString("\n[checks]\n")
		b.WriteString("enabled = " + strconv.FormatBool(c.Enabled) + "\n")
		b.WriteString("required = " + tomlArray(c.Required) + "\n")
		if c.Dispatch != "" {
			b.WriteString("dispatch = " + tomlString(c.Dispatch) + "\n")
		}
	}
	b.WriteString("\n[approvals]\n")
	fmt.Fprintf(&b, "min_lgtms = %d\n", a.MinLGTMs)
	b.WriteString("require_requested_reviewers = " + strconv.FormatBool(a.RequireRequestedReviewers) + "\n")
	b.WriteString("owners_bypass = " + strconv.FormatBool(a.OwnersBypass) + "\n")
	for _, r := range rules {
		b.WriteString("\n[[approvals.rules]]\n")
		b.WriteString("paths = " + tomlArray(r.Paths) + "\n")
		fmt.Fprintf(&b, "min_lgtms = %d\n", r.MinLGTMs)
		if r.OwnerLGTM {
			b.WriteString("owner_lgtm = true\n")
		}
	}
	renderKept(&b, kept)
	return []byte(b.String())
}

// renderBesideScript is Render for a repo with a policy.star: [checks]
// with only its enabled key (when kept sets one) and dispatch, and
// [approvals] with owners_bypass alone.
func renderBesideScript(a Approvals, checks *checkpolicy.Policy, kept Kept) []byte {
	var b strings.Builder
	b.WriteString(renderHeader)
	if checks != nil && (kept.ChecksEnabled != nil || checks.Dispatch != "") {
		b.WriteString("\n[checks]\n")
		if kept.ChecksEnabled != nil {
			b.WriteString("enabled = " + strconv.FormatBool(*kept.ChecksEnabled) + "\n")
		}
		if checks.Dispatch != "" {
			b.WriteString("dispatch = " + tomlString(checks.Dispatch) + "\n")
		}
	}
	b.WriteString("\n[approvals]\n")
	b.WriteString("owners_bypass = " + strconv.FormatBool(a.OwnersBypass) + "\n")
	renderKept(&b, kept)
	return []byte(b.String())
}

// renderKept writes the tables the form does not edit: [prune], [mirror],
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

// NormalizeChecks trims, deduplicates, and sorts p's required names, the
// same way a [checks] table is read.
func NormalizeChecks(p checkpolicy.Policy) checkpolicy.Policy {
	enabled := p.Enabled
	return checkpolicy.Config{Enabled: &enabled, Required: p.Required, Dispatch: p.Dispatch}.Policy(false)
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
