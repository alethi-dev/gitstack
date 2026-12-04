// Package toolchain resolves the build/test/format commands for an arbitrary
// repository, so `gs autostack` validation is not tied to one language. It asks
// an agent (ClaudeResolver) to infer the commands from the repo's files. It
// mirrors the agent-backed pattern of internal/autostack's decompose
// (proposer) and review (reviewer) packages.
package toolchain

// Spec is the set of shell commands (each an argv slice) used to validate a
// repo. An empty slice means "no such step": empty Build skips the per-entry
// build gate, empty Test skips the tip test, empty Format skips formatting.
type Spec struct {
	Build  []string `json:"build"`
	Test   []string `json:"test"`
	Format []string `json:"format"`
}
