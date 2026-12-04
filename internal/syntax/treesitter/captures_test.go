package treesitter

import (
	"strings"
	"testing"
)

func TestClassForCapture(t *testing.T) {
	cases := map[string]string{
		"function":           "ts-function",
		"function.method":    "ts-function",
		"type":               "ts-type",
		"type.builtin":       "ts-type",
		"variable.parameter": "ts-variable-parameter",
		"property":           "ts-property",
		"string":             "ts-string",
		"comment":            "ts-comment",
		"keyword":            "ts-keyword",
	}
	for capture, want := range cases {
		if got := classForCapture(capture); got != want {
			t.Errorf("classForCapture(%q) = %q, want %q", capture, got, want)
		}
	}
	if got := classForCapture("totally.unknown.capture"); got != "" {
		t.Errorf("unknown capture should map to empty, got %q", got)
	}
}

func TestCSSCoversEveryClass(t *testing.T) {
	css := CSS()
	for _, class := range Classes() {
		if !strings.Contains(css, "."+class) {
			t.Errorf("CSS() missing a rule for .%s", class)
		}
	}
	// The four structural tokens the spike gated on must be visually distinct.
	for _, c := range []string{"ts-function", "ts-type", "ts-variable-parameter", "ts-property"} {
		if !strings.Contains(css, "."+c+"{color:") && !strings.Contains(css, "."+c+" {color:") {
			t.Errorf("CSS() missing a color for the structural class .%s", c)
		}
	}
}

func TestCSSLightScopedCoversEveryClass(t *testing.T) {
	css := CSSLight()
	// Every rule must be scoped under [data-theme="light"] so it applies only
	// on light pages and never leaks onto the default dark surface.
	for _, line := range strings.Split(css, "\n") {
		if strings.Contains(line, ".chroma") && !strings.Contains(line, `[data-theme="light"] .chroma`) {
			t.Errorf("CSSLight() has an unscoped rule: %q", line)
		}
	}
	for _, class := range Classes() {
		if !strings.Contains(css, `[data-theme="light"] .chroma .`+class+"{") {
			t.Errorf("CSSLight() missing a scoped rule for .%s", class)
		}
	}
	// Sanity: the light sheet must use the light palette, not a dark hex.
	if strings.Contains(css, "#ff7b72") {
		t.Errorf("CSSLight() contains a dark-palette color (#ff7b72)")
	}
}

func TestCSSVividScopedCoversEveryClass(t *testing.T) {
	for _, tc := range []struct {
		name, css, prefix string
		look              Look
	}{
		{"vivid dark", CSSVivid(), `[data-palette="vivid"][data-theme="dark"] `, LookVividDark},
		{"vivid light", CSSVividLight(), `[data-palette="vivid"][data-theme="light"] `, LookVividLight},
	} {
		// Every rule is scoped under both attributes, so it applies only on
		// vivid pages of its theme.
		for _, line := range strings.Split(tc.css, "\n") {
			if strings.Contains(line, "{") && !strings.HasPrefix(line, tc.prefix) {
				t.Errorf("%s: unscoped rule %q", tc.name, line)
			}
		}
		for _, class := range Classes() {
			c, _ := PaletteColor(class)
			if c.In(tc.look) == "" {
				t.Errorf("%s: .%s has no color", tc.name, class)
			}
			for _, scope := range []string{".chroma .", ".diff-table ."} {
				if want := tc.prefix + scope + class + "{color:" + c.In(tc.look) + ";"; !strings.Contains(tc.css, want) {
					t.Errorf("%s: missing %q", tc.name, want)
				}
			}
		}
	}
}
