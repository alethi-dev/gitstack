package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestMeTimeZone(t *testing.T) {
	t.Parallel()
	sqlDB := dbtest.Open(t)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ('u1', 'j')`); err != nil {
		t.Fatal(err)
	}
	rec := activity.New(sqlDB, sqlDB)
	s := &Server{activity: rec}
	post := func(body string) int {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, activity.TimeZoneURL, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyUser, &users.User{Handle: "j", ULID: "u1"}))
		w := httptest.NewRecorder()
		s.handleMeTimeZone(w, r)
		return w.Code
	}
	zone := func() string {
		t.Helper()
		var z string
		if err := sqlDB.QueryRow(`SELECT time_zone FROM users WHERE ulid = 'u1'`).Scan(&z); err != nil {
			t.Fatal(err)
		}
		return z
	}
	// Warm the cache, so the change below has to invalidate it.
	if name, _, err := rec.Zone(context.Background(), "u1"); err != nil || name != "" {
		t.Fatalf("Zone before = %q, %v", name, err)
	}
	if code := post(`{"timeZone":"America/New_York"}`); code != http.StatusNoContent {
		t.Fatalf("valid zone = %d, want 204", code)
	}
	if z := zone(); z != "America/New_York" {
		t.Fatalf("stored zone = %q", z)
	}
	if name, _, _ := rec.Zone(context.Background(), "u1"); name != "America/New_York" {
		t.Fatalf("cached zone = %q, want the new one", name)
	}
	for _, body := range []string{`{"timeZone":""}`, `{"timeZone":"Mars/Olympus"}`, `{"timeZone":"Local"}`, `{"timeZone":"../../etc/passwd"}`, `{}`, `not json`} {
		if code := post(body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", body, code)
		}
	}
	if z := zone(); z != "America/New_York" {
		t.Fatalf("stored zone after refusals = %q, want unchanged", z)
	}
}
