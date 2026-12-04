package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

// `gsadmin plan clear` calls the clear endpoint and maps its refusals to
// operator-readable errors: a Stripe-managed row names the way out, and an
// unknown namespace reads like `plan set`'s.
func TestPlanClear(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantOut string
		wantErr string
	}{
		{
			name:    "cleared",
			status:  http.StatusOK,
			body:    `{"namespace":"acme","owner":"acme","owner_kind":"org","tier":"free"}`,
			wantOut: "ok: cleared plan for acme; it is free and self-serve again",
		},
		{
			name:    "stripe managed",
			status:  http.StatusConflict,
			body:    `{"error":{"code":"plan_stripe_managed","message":"x"}}`,
			wantErr: "follows a Stripe subscription",
		},
		{
			name:    "unknown namespace",
			status:  http.StatusNotFound,
			body:    `{"error":{"code":"namespace_not_found","message":"x"}}`,
			wantErr: "no such user or org: acme",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()

			var out bytes.Buffer
			err := planClear(context.Background(), adminclient.New(ts.URL, "tok"), &out, "acme", false)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v; want it to contain %q", err, tc.wantErr)
				}
			} else if err != nil || !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("out = %q, err = %v; want %q", out.String(), err, tc.wantOut)
			}
			if want := "DELETE /api/v1/admin/namespaces/acme/plan"; len(calls) != 1 || calls[0] != want {
				t.Errorf("calls = %v; want [%s]", calls, want)
			}
		})
	}
}

// A missing namespace argument is a usage error raised before any config or
// server is consulted.
func TestPlanClearUsage(t *testing.T) {
	if _, err := runGsadmin(t, "plan", "clear"); err == nil || !strings.Contains(err.Error(), "usage: gsadmin plan clear") {
		t.Fatalf("err = %v; want usage error", err)
	}
}
