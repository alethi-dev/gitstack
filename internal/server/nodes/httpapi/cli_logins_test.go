package httpapinode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

type cliLoginsFixture struct {
	adapter *cliLoginsAdapter
	store   *clihandshake.Store
	devs    devices.Store
	user    *users.User
}

func newCLILoginsFixture(t *testing.T) cliLoginsFixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)
	store := clihandshake.NewStore(time.Now, ds)
	uid, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: "joel", DisplayName: "Joel",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		GitHubID:  42, GitHubLogin: "joel",
	}); err != nil {
		t.Fatal(err)
	}
	u, _ := us.ByULID(context.Background(), uid)
	return cliLoginsFixture{adapter: &cliLoginsAdapter{devices: ds, store: store}, store: store, devs: ds, user: u}
}

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return hex.EncodeToString(sum[:])
}

// Approve mints a device named as the CLI named itself and hands its token
// to the handshake; the CLI's claim returns that token.
func TestCLILoginsApproveMintsOneDevice(t *testing.T) {
	f := newCLILoginsFixture(t)
	const verifier = "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hs, code, err := f.store.Begin(context.Background(), challengeOf(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	if err != nil {
		t.Fatal(err)
	}

	devULID, err := f.adapter.Approve(context.Background(), hs, code, f.user)
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	devs := f.devs.ByUser(context.Background(), f.user.ULID)
	if len(devs) != 1 || devs[0].ULID != devULID || devs[0].Name != "joel-mbp" {
		t.Fatalf("devices = %+v; want one named joel-mbp with ULID %s", devs, devULID)
	}
	user, tok, err := f.store.Claim(context.Background(), hs, verifier)
	if err != nil || user != f.user.ULID {
		t.Fatalf("Claim = (%q, %v); want the approving user", user, err)
	}
	if tok == "" || auth.HashToken(tok) != devs[0].TokenHash {
		t.Errorf("claimed token does not match the device's hash")
	}
}

// A login begun as an agent's (gs login --agent) mints an agent device;
// one begun without it mints a person's.
func TestCLILoginsApproveCarriesTheAgentFlag(t *testing.T) {
	f := newCLILoginsFixture(t)
	ctx := context.Background()
	for _, agent := range []bool{true, false} {
		hs, code, err := f.store.Begin(ctx, challengeOf("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{Agent: agent})
		if err != nil {
			t.Fatal(err)
		}
		devULID, err := f.adapter.Approve(ctx, hs, code, f.user)
		if err != nil {
			t.Fatalf("Approve: %v", err)
		}
		d, ok := f.devs.ByULID(ctx, devULID)
		if !ok || d.Agent != agent {
			t.Errorf("device of a login begun with Agent %v: Agent = %v (ok %v)", agent, d.Agent, ok)
		}
	}
}

// A handshake that was already approved or denied, or is gone, mints
// nothing, and leaves no device behind.
func TestCLILoginsApproveRefusesADecidedHandshake(t *testing.T) {
	f := newCLILoginsFixture(t)
	ctx := context.Background()

	approved, approvedCode, _ := f.store.Begin(context.Background(), challengeOf("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	if _, err := f.adapter.Approve(ctx, approved, approvedCode, f.user); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Approve(ctx, approved, approvedCode, f.user); !errors.Is(err, clihandshake.ErrNotPending) {
		t.Errorf("second Approve err = %v; want ErrNotPending", err)
	}

	denied, deniedCode, _ := f.store.Begin(context.Background(), challengeOf("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	if err := f.adapter.Deny(context.Background(), denied); err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Approve(ctx, denied, deniedCode, f.user); !errors.Is(err, clihandshake.ErrNotPending) {
		t.Errorf("Approve after Deny err = %v; want ErrNotPending", err)
	}
	if _, err := f.adapter.Approve(ctx, "never-existed", "BCDF-GHJK", f.user); !errors.Is(err, clihandshake.ErrNotFound) {
		t.Errorf("Approve unknown err = %v; want ErrNotFound", err)
	}

	if devs := f.devs.ByUser(ctx, f.user.ULID); len(devs) != 1 {
		t.Errorf("devices = %d; want 1 (only the first approval mints)", len(devs))
	}
}

// Two approvals racing for one handshake: one wins, the loser's device is
// deleted rather than left as a credential nobody holds.
func TestCLILoginsApproveRaceLeavesOneDevice(t *testing.T) {
	f := newCLILoginsFixture(t)
	ctx := context.Background()
	hs, code, _ := f.store.Begin(context.Background(), challengeOf("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})

	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			_, err := f.adapter.Approve(ctx, hs, code, f.user)
			errs <- err
		}()
	}
	wins := 0
	for i := 0; i < 8; i++ {
		switch err := <-errs; {
		case err == nil:
			wins++
		case !errors.Is(err, clihandshake.ErrNotPending):
			t.Errorf("Approve err = %v; want nil or ErrNotPending", err)
		}
	}
	if wins != 1 {
		t.Errorf("approvals won = %d; want 1", wins)
	}
	if devs := f.devs.ByUser(ctx, f.user.ULID); len(devs) != 1 {
		t.Errorf("devices = %d; want 1", len(devs))
	}
}

// Approving needs the code gs printed: a wrong one mints nothing and
// leaves the login pending for the right one.
func TestCLILoginsApproveRefusesAWrongCode(t *testing.T) {
	f := newCLILoginsFixture(t)
	ctx := context.Background()
	const verifier = "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hs, code, _ := f.store.Begin(ctx, challengeOf(verifier), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})

	for _, wrong := range []string{"", "BCDF-GHJK", "phishing"} {
		if wrong == code {
			continue
		}
		if _, err := f.adapter.Approve(ctx, hs, wrong, f.user); !errors.Is(err, clihandshake.ErrWrongCode) {
			t.Errorf("Approve(code %q) err = %v; want ErrWrongCode", wrong, err)
		}
	}
	if devs := f.devs.ByUser(ctx, f.user.ULID); len(devs) != 0 {
		t.Errorf("devices after wrong codes = %d; want 0", len(devs))
	}
	if _, _, err := f.store.Claim(ctx, hs, verifier); !errors.Is(err, clihandshake.ErrPending) {
		t.Errorf("Claim after wrong codes err = %v; want ErrPending", err)
	}
	if _, err := f.adapter.Approve(ctx, hs, code, f.user); err != nil {
		t.Errorf("Approve with the right code after wrong ones: %v", err)
	}
}

// Too many wrong codes lock the login: the right code no longer approves
// it and no device is minted.
func TestCLILoginsApproveStopsAfterTooManyWrongCodes(t *testing.T) {
	f := newCLILoginsFixture(t)
	ctx := context.Background()
	hs, code, _ := f.store.Begin(ctx, challengeOf("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{})
	var err error
	for i := 0; i < clihandshake.MaxWrongCodes; i++ {
		_, err = f.adapter.Approve(ctx, hs, "wrong", f.user)
	}
	if !errors.Is(err, clihandshake.ErrLocked) {
		t.Fatalf("last wrong code err = %v; want ErrLocked", err)
	}
	if _, err := f.adapter.Approve(ctx, hs, code, f.user); !errors.Is(err, clihandshake.ErrNotPending) {
		t.Errorf("right code after the lock err = %v; want ErrNotPending", err)
	}
	if devs := f.devs.ByUser(ctx, f.user.ULID); len(devs) != 0 {
		t.Errorf("devices = %d; want 0", len(devs))
	}
}

// A login begun by a gs too old to print the code, before a gs that
// prints it was published, approves with no code and mints one device.
func TestCLILoginsApproveCodeOptionalLoginNeedsNoCode(t *testing.T) {
	f := newCLILoginsFixture(t)
	ctx := context.Background()
	hs, _, err := f.store.Begin(ctx, challengeOf("v"), "joel-mbp", "203.0.113.7", clihandshake.BeginOptions{CodeOptional: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.adapter.Approve(ctx, hs, "", f.user); err != nil {
		t.Fatalf("Approve with no code: %v", err)
	}
	if devs := f.devs.ByUser(ctx, f.user.ULID); len(devs) != 1 {
		t.Errorf("devices = %d; want 1", len(devs))
	}
}
