package config

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

func TestCommitConfigValidate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		signing gitcmd.Signing
		wantErr string
	}{
		{name: "signing disabled", signing: gitcmd.Signing{Enabled: false}},
		{name: "signing disabled, stray key ignored", signing: gitcmd.Signing{Enabled: false, Key: "abc"}},
		{name: "enabled with key", signing: gitcmd.Signing{Enabled: true, Key: "KEY123"}},
		{name: "enabled without key", signing: gitcmd.Signing{Enabled: true}, wantErr: "GITSTACK_SIGNING_KEY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CommitConfig{Signing: tc.signing}.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v; want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v; want error containing %q", err, tc.wantErr)
			}
		})
	}
}
