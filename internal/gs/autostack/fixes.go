package autostack

import (
	"context"
	"encoding/json"

	"github.com/alethi-dev/gitstack/internal/autostack/review"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// FixRecord is the Slice-2 output handed to Slice 3: what the gate flagged and
// the exact delta the gate's auto-fixes introduced over the reorganized work.
type FixRecord struct {
	Flags     []review.Finding `json:"flags"`
	GateDelta string           `json:"gate_delta"` // unified diff(head, T_final)
}

// gateDelta is diff(head, target): the union of all auto-fixes, kept separate
// from "your work, reorganized".
func gateDelta(ctx context.Context, wd, head, target string) (string, error) {
	return git(ctx, wd, "diff", "--no-renames", head, target)
}

// writeFixSidecar writes the record to .gitstack/autostack-fixes.json.
func writeFixSidecar(wd string, rec FixRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return manifest.SaveState(wd, "autostack-fixes.json", b)
}
