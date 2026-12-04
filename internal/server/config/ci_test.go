package config

import (
	"strings"
	"testing"
	"time"
)

func TestCIFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     envRuntime
		want    CIConfig
		wantErr string
	}{
		{"defaults", envRuntime{}, CIConfig{PollInterval: DefaultCIPollInterval}, ""},
		{"local with dev auth", envRuntime{BuildkiteMode: "local", DevAuth: true, CIPollInterval: "5s"},
			CIConfig{BuildkiteMode: BuildkiteLocal, PollInterval: 5 * time.Second}, ""},
		{"local without dev auth", envRuntime{BuildkiteMode: "local"}, CIConfig{}, "needs GITSTACK_DEV_AUTH"},
		{"unknown mode", envRuntime{BuildkiteMode: "https://evil.example"}, CIConfig{}, "must be empty"},
		{"too fast a poll", envRuntime{CIPollInterval: "10ms"}, CIConfig{}, "at least 1s"},
		{"not a duration", envRuntime{CIPollInterval: "soon"}, CIConfig{}, "not a duration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ciFromEnv(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ciFromEnv = %v, want an error containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ciFromEnv = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
