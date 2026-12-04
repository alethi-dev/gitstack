package decompose

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ProposeRequest is everything the proposer needs to cut the work.
type ProposeRequest struct {
	Intent  string
	Base    string
	Head    string
	Diff    string
	Changed []FileChange
}

// Proposer turns a change into a proposed stack cut.
type Proposer interface {
	Propose(ctx context.Context, req ProposeRequest) (Cut, error)
}

// StubProposer returns a fixed cut. Used in tests.
type StubProposer struct {
	Result Cut
	Err    error
}

func (s StubProposer) Propose(context.Context, ProposeRequest) (Cut, error) {
	return s.Result, s.Err
}

// buildPrompt renders the instruction sent to the agent. It lists the changed
// files (so the model assigns by path) and includes the diff for context.
func buildPrompt(req ProposeRequest) string {
	var b strings.Builder
	b.WriteString("You are decomposing a code change into the cleanest possible stack of reviews.\n\n")
	b.WriteString("Intent of the change:\n")
	b.WriteString(req.Intent)
	b.WriteString("\n\nChanged files (assign EVERY one to exactly one unit, by exact path):\n")
	for _, fc := range req.Changed {
		fmt.Fprintf(&b, "- [%s] %s\n", fc.Status, fc.Path)
	}
	b.WriteString("\nRules:\n")
	b.WriteString("- Group files into logical units, each a self-contained reviewable idea.\n")
	b.WriteString("- Order units so each one would compile given only the units before it (dependencies first).\n")
	b.WriteString("- Every changed file must appear in exactly one unit; do not invent paths.\n")
	b.WriteString("- Give each unit a short imperative title (a git commit subject).\n\n")
	b.WriteString("Diff for context:\n")
	b.WriteString(req.Diff)
	b.WriteString("\n\nReturn ONLY JSON of the form: ")
	b.WriteString(`{"units":[{"title":"...","files":["path",...]}]}`)
	b.WriteString("\n")
	return b.String()
}

// parseCutJSON unmarshals a cut JSON payload.
func parseCutJSON(data []byte) (Cut, error) {
	var cut Cut
	if err := json.Unmarshal(data, &cut); err != nil {
		return Cut{}, fmt.Errorf("parse cut json: %w", err)
	}
	if len(cut.Units) == 0 {
		return Cut{}, fmt.Errorf("cut json has no units")
	}
	return cut, nil
}
