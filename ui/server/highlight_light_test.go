package server_test

import (
	"strings"
	"testing"

	server "github.com/alethi-dev/gitstack/ui/server"
)

func TestChromaCSSLightScoped(t *testing.T) {
	t.Parallel()
	css := server.ChromaCSSLight()
	if !strings.Contains(css, `[data-theme="light"] .chroma`) {
		t.Errorf("ChromaCSSLight() missing scoped [data-theme=\"light\"] .chroma rule; got:\n%s", css[:min(len(css), 500)])
	}
	// Must NOT have an unscoped .chroma rule (a line starting with ".chroma")
	for _, ln := range strings.Split(css, "\n") {
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, ".chroma") {
			t.Errorf("ChromaCSSLight() has unscoped rule: %q", ln)
		}
	}
}

// Every light sheet sets the .chroma text color itself. Without it the
// default (dark) sheet's near-white color stands on the light background,
// and plain code in a markdown block (READMEs, issues) cannot be read.
func TestChromaCSSLightSetsTextColor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ css, rule, color string }{
		"light":       {server.ChromaCSSLight(), `[data-theme="light"] .chroma { color:`, "color: #1f2328"},
		"vivid light": {server.ChromaCSSVividLight(), `[data-palette="vivid"][data-theme="light"] .chroma { color:`, "color: #0b1730"},
	} {
		var rule string
		for _, ln := range strings.Split(tc.css, "\n") {
			if strings.Contains(ln, tc.rule) {
				rule = ln
			}
		}
		if !strings.Contains(rule, tc.color) {
			t.Errorf("%s: .chroma rule = %q, want %s", name, rule, tc.color)
		}
	}
}
