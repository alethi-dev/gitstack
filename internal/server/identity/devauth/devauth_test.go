package devauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestMintDeviceTokenInsertsUserAndDevice(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)

	tok, deviceULID, err := MintDeviceToken(context.Background(), us, ds, "joel", "test-cli", false)
	if err != nil {
		t.Fatalf("MintDeviceToken: %v", err)
	}
	if tok == "" {
		t.Fatal("empty plaintext token")
	}
	if deviceULID == "" {
		t.Fatal("empty device ULID")
	}

	// User was minted with GitHubID=0 sentinel.
	u, ok := us.ByHandle(context.Background(), "joel")
	if !ok {
		t.Fatal("ByHandle(joel): missing")
	}
	if u.GitHubID != 0 {
		t.Errorf("GitHubID = %d; want 0 (dev sentinel)", u.GitHubID)
	}

	// Device row exists with the same hash and owns the user.
	d, ok := ds.ByTokenHash(context.Background(), auth.HashToken(tok))
	if !ok {
		t.Fatal("ByTokenHash(plaintext-hash): missing")
	}
	if d.UserULID != u.ULID {
		t.Errorf("Device.UserULID = %q; want %q", d.UserULID, u.ULID)
	}
	if d.Name != "test-cli" {
		t.Errorf("Device.Name = %q; want test-cli", d.Name)
	}
	if d.Agent {
		t.Error("Device.Agent = true; want a person's token")
	}
}

// agent mints an agent's token for the same user.
func TestMintDeviceTokenMintsAnAgentToken(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)

	tok, _, err := MintDeviceToken(context.Background(), us, ds, "joel", "joel-agent", true)
	if err != nil {
		t.Fatalf("MintDeviceToken: %v", err)
	}
	d, ok := ds.ByTokenHash(context.Background(), auth.HashToken(tok))
	if !ok || !d.Agent {
		t.Errorf("Device.Agent = %v (ok %v); want true", d.Agent, ok)
	}
}

func TestMintDeviceTokenReusesExistingUser(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)

	_, _, err := MintDeviceToken(context.Background(), us, ds, "joel", "first", false)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := us.ByHandle(context.Background(), "joel")

	tok2, _, err := MintDeviceToken(context.Background(), us, ds, "joel", "second", false)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := us.ByHandle(context.Background(), "joel")
	if second.ULID != first.ULID {
		t.Errorf("second mint created a new user; ULID went %q → %q", first.ULID, second.ULID)
	}

	// Both tokens land as separate device rows under the same user. The
	// second token resolves via devices.Store.ByTokenHash.
	if devs := ds.ByUser(context.Background(), second.ULID); len(devs) != 2 {
		t.Errorf("device count = %d; want 2", len(devs))
	}
	d, ok := ds.ByTokenHash(context.Background(), auth.HashToken(tok2))
	if !ok || d.UserULID != second.ULID {
		t.Errorf("ByTokenHash(latest) = (%+v, %v); want user %q", d, ok, second.ULID)
	}
}

func TestMintDeviceTokenRejectsInvalidHandle(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)

	if _, _, err := MintDeviceToken(context.Background(), us, ds, "Bad Handle!", "x", false); err == nil {
		t.Errorf("invalid handle: nil error; want failure")
	}
	if _, _, err := MintDeviceToken(context.Background(), us, ds, "", "x", false); err == nil {
		t.Errorf("empty handle: nil error; want failure")
	}
}

func TestMintDeviceTokenRejectsEmptyDeviceName(t *testing.T) {
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)
	if _, _, err := MintDeviceToken(context.Background(), us, ds, "joel", "", false); err == nil {
		t.Errorf("empty device name: nil error; want failure")
	}
}

// recordMint stands in for the server's session mint (httpapi's
// mintSession, tested there): it records whom it signed in.
func recordMint(signedIn *[]string) Mint {
	return func(_ http.ResponseWriter, _ *http.Request, u *users.User) (*users.User, error) {
		*signedIn = append(*signedIn, u.ULID)
		return u, nil
	}
}

func TestHandleDevLoginSignsInThroughMint(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	var signedIn []string
	h := HandleDevLogin(us, recordMint(&signedIn))

	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login",
		strings.NewReader(`{"handle":"joel"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200; body=%s", w.Code, w.Body.String())
	}
	var body struct {
		ULID   string `json:"ulid"`
		Handle string `json:"handle"`
	}
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Handle != "joel" {
		t.Errorf("Handle = %q; want joel", body.Handle)
	}
	if body.ULID == "" {
		t.Errorf("empty ULID in body")
	}
	if len(signedIn) != 1 || signedIn[0] != body.ULID {
		t.Errorf("minted for %v; want [%s]", signedIn, body.ULID)
	}
}

func TestHandleDevLoginRefusesDisabledAccount(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	if err := us.Add(context.Background(), users.User{ULID: "01HZ" + strings.Repeat("D", 22), Handle: "gone", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	var signedIn []string
	h := HandleDevLogin(us, recordMint(&signedIn))
	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login", strings.NewReader(`{"handle":"gone"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || len(signedIn) != 0 {
		t.Errorf("status = %d, minted for %v; want 403 and no session", w.Code, signedIn)
	}
}

func TestHandleDevLoginUpsertsMissingUser(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	var signedIn []string
	h := HandleDevLogin(us, recordMint(&signedIn))

	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login",
		strings.NewReader(`{"handle":"newbie"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200", w.Code)
	}
	u, ok := us.ByHandle(req.Context(), "newbie")
	if !ok {
		t.Fatal("user not upserted")
	}
	if u.GitHubID != 0 {
		t.Errorf("GitHubID = %d; want 0 (dev sentinel)", u.GitHubID)
	}
}

func TestHandleDevLoginRejectsInvalidHandle(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	var signedIn []string
	h := HandleDevLogin(us, recordMint(&signedIn))

	cases := []string{
		`{"handle":""}`,
		`{"handle":"Bad Handle!"}`,
		`{}`,
	}
	for _, body := range cases {
		req := httptest.NewRequest(http.MethodPost, "/auth/dev/login", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %q: status = %d; want 400", body, w.Code)
		}
	}
}

func TestHandleDevLoginRejectsMalformedJSON(t *testing.T) {
	us := users.NewPostgresStore(dbtest.Open(t))
	var signedIn []string
	h := HandleDevLogin(us, recordMint(&signedIn))
	req := httptest.NewRequest(http.MethodPost, "/auth/dev/login",
		strings.NewReader(`{not json`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d; want 400", w.Code)
	}
}
