package server

import (
	"net/http/httptest"
	"testing"
)

func TestReplaceLeadingSegments(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, path string
		segs       []string
		want       string
		wantOK     bool
	}{
		{"namespace", "/Alice", []string{"alice"}, "/alice", true},
		{"namespace with rest", "/Alice/web/stacks", []string{"alice"}, "/alice/web/stacks", true},
		{"repo", "/ALICE/web/reviews/R1", []string{"alice", "Web"}, "/alice/Web/reviews/R1", true},
		{"repo only", "/alice/web", []string{"alice", "Web"}, "/alice/Web", true},
		{"keeps query", "/alice/web?branch=main", []string{"alice", "Web"}, "/alice/Web?branch=main", true},
		{"keeps escapes in the rest", "/alice/web/blob/main/a%20b.md", []string{"alice", "Web"}, "/alice/Web/blob/main/a%20b.md", true},

		{"segment differs beyond case", "/alice/webs", []string{"alice", "Web"}, "", false},
		{"too few segments", "/alice", []string{"alice", "Web"}, "", false},
		{"empty segment", "//web", []string{"", "web"}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := replaceLeadingSegments(httptest.NewRequest("GET", tt.path, nil), tt.segs...)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("replaceLeadingSegments(%q, %q) = %q, %v; want %q, %v", tt.path, tt.segs, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
