package decompose

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/autostack/agent"
)

// ClaudeProposer asks the on-PATH `claude` CLI (print mode) to propose a cut,
// retrying with a stricter reprompt when the reply is not parseable JSON.
type ClaudeProposer struct {
	// run executes one prompt and returns the model's raw reply; defaults to
	// agent.Claude. Injected in tests.
	run agent.Runner
}

func (c ClaudeProposer) Propose(ctx context.Context, req ProposeRequest) (Cut, error) {
	return agent.Ask(ctx, c.run, buildPrompt(req), parseCutJSON, "claude proposer")
}
