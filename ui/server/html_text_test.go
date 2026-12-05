package server

import "testing"

func TestHTMLText(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"": "",
		"<p>Auth <strong>end to end</strong></p>": "Auth end to end",
		"<p>see <a href=\"/x\">the doc</a>.</p>":  "see the doc.",
		"<p>a &amp; b</p>\n<p>c</p>":              "a & b c",
	}
	for in, want := range cases {
		if got := htmlText(in); got != want {
			t.Errorf("htmlText(%q) = %q, want %q", in, got, want)
		}
	}
}
