package ui

import (
	"slices"
	"testing"
)

func TestOpenerCommand(t *testing.T) {
	const url = "https://h/x?a=1&calc.exe"
	cases := []struct {
		goos     string
		wantName string
		wantArgs []string
	}{
		{"windows", "rundll32", []string{"url.dll,FileProtocolHandler", url}},
		{"darwin", "open", []string{url}},
		{"linux", "xdg-open", []string{url}},
	}
	for _, tc := range cases {
		t.Run(tc.goos, func(t *testing.T) {
			name, args := openerCommand(tc.goos, url)
			if name != tc.wantName || !slices.Equal(args, tc.wantArgs) {
				t.Errorf("openerCommand(%q) = %q %q; want %q %q", tc.goos, name, args, tc.wantName, tc.wantArgs)
			}
		})
	}
}
