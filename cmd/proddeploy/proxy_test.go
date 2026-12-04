package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// CheckProxy reads production's own word on whether the deploy job's
// request came through a proxy it trusts: yes, no, or unknown when the
// build predates the report or the site does not answer.
func TestCheckProxy(t *testing.T) {
	cases := []struct {
		name    string
		reply   func(w http.ResponseWriter)
		want    string
		verdict ProxyVerdict
		reason  string
	}{
		{name: "trusted", reply: reply(newBuild, 200, `{"version":"x","via_trusted_proxy":true}`), verdict: ProxyTrusted},
		{name: "untrusted", reply: reply(newBuild, 200, `{"version":"x","via_trusted_proxy":false}`), verdict: ProxyUntrusted},
		{name: "a build from before the report", reply: reply(oldBuild, 200, ready), verdict: ProxyUnknown, reason: "predates"},
		{name: "a failing health check still reports it", reply: reply(newBuild, 503, `{"via_trusted_proxy":false,"error":"component unavailable"}`), verdict: ProxyUntrusted},
		{name: "not JSON", reply: reply(newBuild, 502, `<html>bad gateway</html>`), verdict: ProxyUnknown, reason: "502"},
		{name: "an answer from another build", reply: reply(oldBuild, 200, `{"via_trusted_proxy":true}`), want: "0123456", verdict: ProxyUnknown, reason: "not 0123456"},
		{name: "the target build's answer", reply: reply(newBuild, 200, `{"via_trusted_proxy":true}`), want: "0123456", verdict: ProxyTrusted},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := healthServer(t, tc.reply)
			got, reason := CheckProxy(context.Background(), nil, srv.URL, tc.want)
			if got != tc.verdict || !strings.Contains(reason, tc.reason) {
				t.Errorf("CheckProxy = %v %q; want %v with %q", got, reason, tc.verdict, tc.reason)
			}
		})
	}
	if got, reason := CheckProxy(context.Background(), nil, "http://127.0.0.1:1", ""); got != ProxyUnknown || reason == "" {
		t.Errorf("unreachable: %v %q; want unknown with a reason", got, reason)
	}
}
