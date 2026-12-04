package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func previewServer(t *testing.T) string {
	t.Helper()
	uid, _ := ulid.New()
	ts, _ := newServerWithUsers(t, []users.User{{
		ULID: uid, Handle: "alice", DisplayName: "Alice",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}})
	return ts.URL
}

func postPreview(t *testing.T, base, token string, payload []byte) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/api/v1/markdown/preview", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res, body
}

func previewJSON(body string) []byte {
	b, _ := json.Marshal(map[string]string{"body": body})
	return b
}

func TestMarkdownPreviewRequiresAuth(t *testing.T) {
	t.Parallel()
	base := previewServer(t)
	res, _ := postPreview(t, base, "", previewJSON("hello"))
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous preview status = %d; want 401", res.StatusCode)
	}
}

func TestMarkdownPreviewRendersLikePostedComments(t *testing.T) {
	t.Parallel()
	base := previewServer(t)
	src := "- one\n- two\n\nuse `go test`\n\n```go\nfunc main() {}\n```\n"
	res, body := postPreview(t, base, aliceToken, previewJSON(src))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; body %v", res.StatusCode, body)
	}
	html, _ := body["html"].(string)
	for _, want := range []string{"<ul>", "<li>one</li>", "<code>go test</code>", "<pre", "chroma"} {
		if !strings.Contains(html, want) {
			t.Errorf("preview html missing %q:\n%s", want, html)
		}
	}
	posted, err := markdown.Render("any-comment", src)
	if err != nil {
		t.Fatal(err)
	}
	if html != posted {
		t.Errorf("preview differs from the posted-comment render:\npreview %s\nposted  %s", html, posted)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store", cc)
	}
}

func TestMarkdownPreviewSanitizes(t *testing.T) {
	t.Parallel()
	base := previewServer(t)
	src := "<script>alert(1)</script>\n\n[click](javascript:alert(1)) <a href=\"javascript:alert(2)\">x</a> <img src=\"https://example.com/a.png\">"
	_, body := postPreview(t, base, aliceToken, previewJSON(src))
	html, _ := body["html"].(string)
	for _, bad := range []string{"<script", "javascript:", "<img"} {
		if strings.Contains(strings.ToLower(html), bad) {
			t.Errorf("preview html kept %q:\n%s", bad, html)
		}
	}
}

func TestMarkdownPreviewSizeCap(t *testing.T) {
	t.Parallel()
	base := previewServer(t)
	res, body := postPreview(t, base, aliceToken, previewJSON(strings.Repeat("a", ops.MaxBodyBytes+1)))
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized preview status = %d (%v); want 413", res.StatusCode, body)
	}
	res, _ = postPreview(t, base, aliceToken, previewJSON(strings.Repeat("a", ops.MaxBodyBytes)))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("preview at exactly the cap status = %d; want 200", res.StatusCode)
	}
	// An envelope far past the cap is cut off while reading.
	res, _ = postPreview(t, base, aliceToken, previewJSON(strings.Repeat("\u00e9", ops.MaxBodyBytes)))
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized envelope status = %d; want 413", res.StatusCode)
	}
}
