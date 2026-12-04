package httpapinode

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
)

func TestUIServerPublicURLUsesCanonicalRuntimeOrigin(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{
			name: "unconfigured runtime excludes effective localhost fallback",
			cfg: config.Config{
				PublicURL: "http://localhost:8080",
			},
			want: "",
		},
		{
			name: "configured runtime supplies canonical origin",
			cfg: config.Config{
				PublicURL:          "https://gitstack.example",
				CanonicalPublicURL: "https://gitstack.example",
			},
			want: "https://gitstack.example",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := uiServerPublicURL(serverconfig.Output{Config: &tt.cfg})
			if got != tt.want {
				t.Fatalf("uiServerPublicURL() = %q; want %q", got, tt.want)
			}
		})
	}
}
