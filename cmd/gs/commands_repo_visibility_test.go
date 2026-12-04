package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// TestSendRepoVisibility checks the PATCH gs sends and how each refusal reads.
func TestSendRepoVisibility(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		resp    string
		wantErr string
	}{
		{"ok", http.StatusOK, `{"visibility":"public"}`, ""},
		{"unauthorized", http.StatusUnauthorized, ``, "not signed in"},
		{"not an owner", http.StatusForbidden, `{"error":{"code":"forbidden","message":"x"}}`, "only an owner of alice/site"},
		{"not found", http.StatusNotFound, `{"error":{"code":"not_found","message":"x"}}`, "repository alice/site not found"},
		{"plan", http.StatusPaymentRequired, `{"error":{"code":"plan_required","message":"Move to Pro"}}`, "Move to Pro"},
		{"gateway", http.StatusBadGateway, ``, "server returned 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath, gotAuth = r.Method, r.URL.Path, r.Header.Get("Authorization")
				b, _ := io.ReadAll(r.Body)
				gotBody = string(b)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.resp))
			}))
			defer srv.Close()

			err := sendRepoVisibility(context.Background(), srv.URL, "tok123", "alice", "site", "public")
			if tc.wantErr == "" && err != nil {
				t.Fatalf("err = %v; want nil", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v; want it to contain %q", err, tc.wantErr)
			}
			if gotMethod != http.MethodPatch || gotPath != "/api/v1/repos/alice/site" || gotAuth != "Bearer tok123" {
				t.Errorf("request = %s %s auth %q; want PATCH /api/v1/repos/alice/site with the bearer token", gotMethod, gotPath, gotAuth)
			}
			if gotBody != `{"visibility":"public"}` {
				t.Errorf("body = %s; want {\"visibility\":\"public\"}", gotBody)
			}
		})
	}
}

// TestFetchRepoVisibility reads the current visibility with a GET, so an
// unchanged repo can be reported without a prompt.
func TestFetchRepoVisibility(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_, _ = w.Write([]byte(`{"namespace":"alice","name":"site","visibility":"private"}`))
	}))
	defer srv.Close()

	got, err := fetchRepoVisibility(context.Background(), srv.URL, "tok123", "alice", "site")
	if err != nil || got != "private" {
		t.Fatalf("fetchRepoVisibility = %q, %v; want private", got, err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/v1/repos/alice/site" {
		t.Errorf("request = %s %s; want GET /api/v1/repos/alice/site", gotMethod, gotPath)
	}
}

// TestConfirmRepoVisibility: --force skips the prompt, and without it a
// session with no terminal on stdin (as under go test) refuses instead of
// waiting on an answer nobody can give.
func TestConfirmRepoVisibility(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		wantErr string
	}{
		{[]string{"cmd", "--force"}, ""},
		{[]string{"cmd", "-f"}, ""},
		{[]string{"cmd"}, "refusing to make alice/site public without confirmation; re-run with --force"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var got error
			cmd := &cli.Command{
				Name:  "cmd",
				Flags: []cli.Flag{&cli.BoolFlag{Name: "force", Aliases: []string{"f"}}},
				Action: func(_ context.Context, c *cli.Command) error {
					got = confirmRepoVisibility(c, "alice/site", "public", 0)
					return nil
				},
			}
			if err := cmd.Run(context.Background(), tc.args); err != nil {
				t.Fatal(err)
			}
			if tc.wantErr == "" && got != nil {
				t.Fatalf("confirm = %v; want nil", got)
			}
			if tc.wantErr != "" && (got == nil || got.Error() != tc.wantErr) {
				t.Fatalf("confirm = %v; want %q", got, tc.wantErr)
			}
		})
	}
}
