package login

import "testing"

func TestNormalizeURL(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:8473":   "http://127.0.0.1:8473",
		"http://127.0.0.1:8473/":  "http://127.0.0.1:8473",
		"HTTP://Localhost:8473":   "http://localhost:8473",
		"http://example.com:80":   "http://example.com",
		"https://example.com:443": "https://example.com",
	}
	for in, want := range cases {
		got, err := NormalizeURL(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got != want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
}
