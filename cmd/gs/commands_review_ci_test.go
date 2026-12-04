package main

import (
	"context"
	"strings"
	"testing"
)

// --cancel takes an approval back; --allow-ci-changes gives one. Together
// they are a usage error, refused before gs talks to the server.
func TestReviewCICancelWithAllowCIChangesIsAUsageError(t *testing.T) {
	err := newCommand().Run(context.Background(), []string{"gs", "review", "ci", "R4", "--cancel", "--allow-ci-changes"})
	if err == nil || !strings.Contains(err.Error(), "--cancel and --allow-ci-changes are mutually exclusive") {
		t.Fatalf("err = %v; want the usage error", err)
	}
}

// --tip names the tip an approval confirms, so it has no place on a cancel.
func TestReviewCICancelWithTipIsAUsageError(t *testing.T) {
	err := newCommand().Run(context.Background(), []string{"gs", "review", "ci", "R4", "--cancel", "--tip", "3f9c2a1"})
	if err == nil || !strings.Contains(err.Error(), "--cancel and --tip are mutually exclusive") {
		t.Fatalf("err = %v; want the usage error", err)
	}
}
