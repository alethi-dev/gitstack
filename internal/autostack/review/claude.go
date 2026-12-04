package review

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/autostack/agent"
)

// ClaudeReviewer asks the on-PATH `claude` CLI (print mode) to review one entry.
type ClaudeReviewer struct {
	// run executes one prompt and returns the model's raw reply; defaults to
	// agent.Claude. Injected in tests.
	run agent.Runner
}

func (c ClaudeReviewer) Review(ctx context.Context, ec EntryContext) ([]Finding, error) {
	fs, err := agent.Ask(ctx, c.run, buildReviewPrompt(ec), parseFindings, "claude reviewer")
	if err != nil {
		return nil, err
	}
	for i := range fs {
		fs[i].Entry = ec.Index
	}
	return fs, nil
}

// findingJSON is the wire shape; kind is a string we map to FindingKind.
type findingJSON struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Category string `json:"category"`
	Kind     string `json:"kind"`
	Message  string `json:"message"`
	Patch    string `json:"patch"`
}

func parseFindings(data []byte) ([]Finding, error) {
	var wire struct {
		Findings []findingJSON `json:"findings"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, fmt.Errorf("parse findings json: %w", err)
	}
	out := make([]Finding, 0, len(wire.Findings))
	for _, f := range wire.Findings {
		kind := Flag
		if strings.EqualFold(strings.TrimSpace(f.Kind), "autofix") {
			kind = AutoFix
		}
		// An autofix with no patch is unusable; downgrade to a flag.
		if kind == AutoFix && strings.TrimSpace(f.Patch) == "" {
			kind = Flag
		}
		out = append(out, Finding{
			File: f.File, Line: f.Line, Category: f.Category,
			Kind: kind, Message: f.Message, Patch: f.Patch,
		})
	}
	return out, nil
}

func buildReviewPrompt(ec EntryContext) string {
	var b strings.Builder
	b.WriteString("You are reviewing ONE entry of a stacked code change for bugs, security issues, mismatch with intent, and missing docs.\n\n")
	fmt.Fprintf(&b, "Overall intent of the whole change:\n%s\n\n", ec.Intent)
	fmt.Fprintf(&b, "This entry (#%d): %s\n\n", ec.Index+1, ec.Title)
	if strings.TrimSpace(ec.BuildOutput) != "" {
		fmt.Fprintf(&b, "This entry FAILS TO COMPILE. Compiler output:\n%s\n\n", ec.BuildOutput)
	}
	b.WriteString("Diff of this entry:\n")
	b.WriteString(ec.Diff)
	b.WriteString("\n\nFor each issue, decide:\n")
	b.WriteString("- kind \"autofix\": you are confident in a mechanical fix. Provide a unified-diff `patch` (git apply format) that fixes it.\n")
	b.WriteString("- kind \"flag\": it is a judgement call or you are unsure. Provide a message only; do NOT guess a patch.\n\n")
	b.WriteString("Return ONLY JSON of the form: ")
	b.WriteString(`{"findings":[{"file":"path","line":N,"category":"bug|security|intent|docs|build","kind":"autofix|flag","message":"...","patch":"<unified diff, autofix only>"}]}`)
	b.WriteString("\nReturn an empty findings array if the entry is clean.\n")
	return b.String()
}
