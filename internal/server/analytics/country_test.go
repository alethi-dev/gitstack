package analytics

import (
	"net/http/httptest"
	"testing"
)

func TestVisitorCountry(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   string
	}{
		{"US", "US"},
		{"DE", "DE"},
		{"", ""},
		{"XX", ""},
		{"T1", ""},
		{"us", ""},
		{"USA", ""},
		{"U1", ""},
		{"<s", ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		if tc.header != "" {
			r.Header.Set("Cf-Ipcountry", tc.header)
		}
		if got := VisitorCountry(r); got != tc.want {
			t.Errorf("Cf-Ipcountry %q: got %q, want %q", tc.header, got, tc.want)
		}
	}
}
