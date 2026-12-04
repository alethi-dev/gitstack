package config

import "testing"

// The noreply host is the public URL's host: no scheme, port or path.
func TestNoreplyHost(t *testing.T) {
	for publicURL, want := range map[string]string{
		"https://gitstack.sh":            "gitstack.sh",
		"https://GitStack.example.com/":  "gitstack.example.com",
		"http://127.0.0.1:20412":         "127.0.0.1",
		"https://git.example.com:8443/x": "git.example.com",
		"http://[::1]:8080":              "::1",
		"":                               "localhost",
		"::not a url":                    "localhost",
	} {
		if got := (&Config{PublicURL: publicURL}).NoreplyHost(); got != want {
			t.Errorf("NoreplyHost(%q) = %q; want %q", publicURL, got, want)
		}
	}
	if got := (*Config)(nil).NoreplyHost(); got != "localhost" {
		t.Errorf("nil config = %q; want localhost", got)
	}
}
