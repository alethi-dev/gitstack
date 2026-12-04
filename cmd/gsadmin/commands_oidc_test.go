package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
)

// rewrite-issuer refuses to move anything until the operator says it is
// the same provider with the same subjects and repeats the old issuer; a
// dry run needs neither. It posts the server's confirmation phrase.
func TestOIDCRewriteIssuerGuards(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/oidc/rewrite-issuer" || r.Header.Get("Authorization") != "Bearer admin-tok" {
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"from": body["from"], "to": "https://sso.example", "dry_run": body["dry_run"], "identities": 3, "users": 2,
		})
	}))
	defer srv.Close()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("default_env = \"t\"\n[env.t]\nserver = \""+srv.URL+"\"\ntoken = \"admin-tok\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(config.PathEnv, cfgPath)

	const old = "https://old-sso.example"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{old}, "--same-provider-same-subjects"},
		{[]string{"--same-provider-same-subjects", old}, "without confirmation"},
		{[]string{"--same-provider-same-subjects", "--yes", "https://other.example", old}, "does not match"},
	} {
		_, err := runGsadmin(t, append([]string{"oidc", "rewrite-issuer"}, tc.args...)...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("rewrite-issuer %v: err = %v; want one naming %q", tc.args, err, tc.want)
		}
	}
	if len(got) != 0 {
		t.Fatalf("a refused rewrite reached the server: %v", got)
	}

	out, err := runGsadmin(t, "oidc", "rewrite-issuer", "--dry-run", old+"/")
	if err != nil || !strings.Contains(out, "dry run: 3 identities (2 users)") {
		t.Fatalf("dry run: %q, %v", out, err)
	}
	if got[0]["dry_run"] != true || got[0]["from"] != old || got[0]["confirm"] != "" {
		t.Errorf("dry run sent %v", got[0])
	}
	out, err = runGsadmin(t, "oidc", "rewrite-issuer", "--same-provider-same-subjects", "--yes", old, old)
	if err != nil || !strings.Contains(out, "ok: moved 3 identities (2 users)") {
		t.Fatalf("rewrite: %q, %v", out, err)
	}
	if got[1]["confirm"] != "same provider, same subjects" || got[1]["dry_run"] != false {
		t.Errorf("rewrite sent %v", got[1])
	}
}
