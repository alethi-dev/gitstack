package clihandshake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// fixedClock returns a controllable clock for time-injection tests.
type fixedClock struct{ t time.Time }

func (c *fixedClock) Now() time.Time { return c.t }

func newTestStore(t *testing.T) (*Store, *fixedClock, devices.Store) {
	t.Helper()
	clk := &fixedClock{t: time.Date(2026, 5, 31, 12, 0, 0, 0, time.UTC)}
	ds := devices.NewSQLiteStore(dbtest.Open(t))
	s := NewStore(clk.Now, ds)
	return s, clk, ds
}

// testIP is the address the tests start their handshakes from.
const testIP = "203.0.113.7"

// floodIP is a distinct address per i, for tests that fill the store.
func floodIP(i int) string { return fmt.Sprintf("198.51.%d.%d", i/256, i%256) }

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestBeginReturnsHandshakeIDAndStoresPending(t *testing.T) {
	s, clk, _ := newTestStore(t)
	verifier := "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	challenge := sha256Hex(verifier)

	id, _, err := s.Begin(context.Background(), challenge, "joel-mbp", testIP, BeginOptions{})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if id == "" {
		t.Fatal("empty handshake_id")
	}
	got, ok := s.peek(id) // internal test-only accessor; see below
	if !ok {
		t.Fatalf("Pending under %q missing", id)
	}
	if got.Status != StatusPending {
		t.Errorf("Status = %v; want StatusPending", got.Status)
	}
	if got.CodeChallenge != challenge {
		t.Errorf("CodeChallenge = %q; want %q", got.CodeChallenge, challenge)
	}
	if got.DeviceName != "joel-mbp" {
		t.Errorf("DeviceName = %q; want joel-mbp", got.DeviceName)
	}
	if !got.StartedAt.Equal(clk.t) {
		t.Errorf("StartedAt = %v; want %v", got.StartedAt, clk.t)
	}
	if got.StartIP != testIP {
		t.Errorf("StartIP = %q; want %q", got.StartIP, testIP)
	}
	wantExp := clk.t.Add(10 * time.Minute)
	if !got.ExpiresAt.Equal(wantExp) {
		t.Errorf("ExpiresAt = %v; want %v", got.ExpiresAt, wantExp)
	}
}

func TestBeginRejectsEmptyChallengeAndDeviceName(t *testing.T) {
	s, _, _ := newTestStore(t)
	if _, _, err := s.Begin(context.Background(), "", "joel-mbp", testIP, BeginOptions{}); err == nil {
		t.Errorf("empty challenge: nil error; want failure")
	}
	if _, _, err := s.Begin(context.Background(), "abc", "", testIP, BeginOptions{}); err == nil {
		t.Errorf("empty device name: nil error; want failure")
	}
}

func TestClaimBeforeMarkReadyReturnsErrPending(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})

	_, _, err := s.Claim(context.Background(), id, verifier)
	if err != ErrPending {
		t.Errorf("Claim before MarkReady: err=%v; want ErrPending", err)
	}
	// The row must still be present — pending is the polling state.
	if _, ok := s.peek(id); !ok {
		t.Errorf("Pending row removed on ErrPending; want preserved")
	}
}

func TestClaimAfterMarkReadyReturnsTokenAndDeletesRow(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	if err := s.MarkReady(context.Background(), id, "01J00000000000000000000ABC", "01J00000000000000000000DEF", "plaintext-tok"); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	gotUser, gotTok, err := s.Claim(context.Background(), id, verifier)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if gotUser != "01J00000000000000000000ABC" {
		t.Errorf("UserULID = %q; want 01J00000000000000000000A", gotUser)
	}
	if gotTok != "plaintext-tok" {
		t.Errorf("token = %q; want plaintext-tok", gotTok)
	}
	if _, ok := s.peek(id); ok {
		t.Errorf("row still present after successful Claim; want deleted")
	}
}

func TestClaimSecondCallReturnsErrNotFound(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	_ = s.MarkReady(context.Background(), id, "u", "d", "t")
	_, _, _ = s.Claim(context.Background(), id, verifier)
	if _, _, err := s.Claim(context.Background(), id, verifier); err != ErrNotFound {
		t.Errorf("second Claim: err=%v; want ErrNotFound", err)
	}
}

func TestClaimWithWrongVerifierReturnsErrProofMismatchAndDeletesRow(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	_ = s.MarkReady(context.Background(), id, "u", "d", "t")

	_, _, err := s.Claim(context.Background(), id, "wrong-verifier")
	if err != ErrProofMismatch {
		t.Errorf("wrong verifier: err=%v; want ErrProofMismatch", err)
	}
	if _, ok := s.peek(id); ok {
		t.Errorf("row still present after ErrProofMismatch; want deleted (block brute force)")
	}
}

func TestClaimUnknownIDReturnsErrNotFound(t *testing.T) {
	s, _, _ := newTestStore(t)
	if _, _, err := s.Claim(context.Background(), "never-existed", "v"); err != ErrNotFound {
		t.Errorf("unknown id: err=%v; want ErrNotFound", err)
	}
}

func TestMarkReadyOnUnknownIDReturnsErrNotFound(t *testing.T) {
	s, _, _ := newTestStore(t)
	if err := s.MarkReady(context.Background(), "never-existed", "u", "d", "t"); err != ErrNotFound {
		t.Errorf("MarkReady on unknown id: err=%v; want ErrNotFound", err)
	}
}

// rerunStore models a shared backend whose Update loses a race: fn sees the
// live row, a concurrent writer removes it, and Update runs fn again.
type rerunStore struct{ ttlstore.Store[Pending] }

func (r rerunStore) Update(ctx context.Context, key string, fn func(Pending, bool) (Pending, time.Time, bool)) error {
	v, ok, err := r.Get(ctx, key)
	if err != nil {
		return err
	}
	fn(v, ok)
	if _, _, err := r.Take(ctx, key); err != nil {
		return err
	}
	return r.Store.Update(ctx, key, fn)
}

// TestClaimRetriedAfterLostRaceReturnsNotFound: a Claim whose first fn call
// saw a Ready row but lost the race must not hand out the token.
func TestClaimRetriedAfterLostRaceReturnsNotFound(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	if err := s.MarkReady(context.Background(), id, "u", "d", "t"); err != nil {
		t.Fatalf("MarkReady: %v", err)
	}
	s.items = rerunStore{s.items}
	user, tok, err := s.Claim(context.Background(), id, verifier)
	if err != ErrNotFound || user != "" || tok != "" {
		t.Errorf("Claim after lost race = (%q, %q, %v); want (\"\", \"\", ErrNotFound)", user, tok, err)
	}
}

// TestMarkReadyRetriedAfterLostRaceReturnsNotFound: a MarkReady whose retry
// finds the row gone must report ErrNotFound.
func TestMarkReadyRetriedAfterLostRaceReturnsNotFound(t *testing.T) {
	s, _, _ := newTestStore(t)
	id, _, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	s.items = rerunStore{s.items}
	if err := s.MarkReady(context.Background(), id, "u", "d", "t"); err != ErrNotFound {
		t.Errorf("MarkReady after lost race: err=%v; want ErrNotFound", err)
	}
}

func TestSweepRemovesExpiredPendingRows(t *testing.T) {
	s, clk, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	_, _, _ = s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})

	clk.t = clk.t.Add(11 * time.Minute)
	s.Sweep(context.Background())
	// Len counts expired rows until they are removed; peek would hide one.
	if n, _ := s.Len(context.Background()); n != 0 {
		t.Errorf("expired pending row not swept (Len = %d)", n)
	}
}

func TestSweepDeletesOrphanDeviceOnReadyExpiry(t *testing.T) {
	s, clk, ds := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})

	plaintext, _ := auth.NewToken()
	devULID := "01J00000000000000000000DEF"
	if err := ds.Create(context.Background(), devices.Device{
		ULID: devULID, UserULID: "01J00000000000000000000ABC",
		Name: "joel-mbp", TokenHash: auth.HashToken(plaintext),
		CreatedAt: clk.t.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReady(context.Background(), id, "01J00000000000000000000ABC", devULID, plaintext); err != nil {
		t.Fatal(err)
	}

	clk.t = clk.t.Add(11 * time.Minute)
	s.Sweep(context.Background())
	if n, _ := s.Len(context.Background()); n != 0 {
		t.Errorf("expired ready row not swept (Len = %d)", n)
	}
	if _, ok := ds.ByULID(context.Background(), devULID); ok {
		t.Errorf("orphan device row not deleted on Ready-expiry sweep")
	}
}

// TestExpiredClaimDeletesOrphanDevice: a Claim that finds a Ready row
// expired reclaims it like Sweep does, orphan device included, rather than
// dropping the row and leaving its device behind.
func TestExpiredClaimDeletesOrphanDevice(t *testing.T) {
	s, clk, ds := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	devULID := "01J00000000000000000000DEF"
	if err := ds.Create(context.Background(), devices.Device{
		ULID: devULID, UserULID: "01J00000000000000000000ABC",
		Name: "joel-mbp", TokenHash: auth.HashToken("tok"),
		CreatedAt: clk.t.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReady(context.Background(), id, "01J00000000000000000000ABC", devULID, "tok"); err != nil {
		t.Fatal(err)
	}

	clk.t = clk.t.Add(11 * time.Minute)
	if _, _, err := s.Claim(context.Background(), id, verifier); err != ErrNotFound {
		t.Fatalf("Claim of an expired row: err=%v; want ErrNotFound", err)
	}
	if _, ok := ds.ByULID(context.Background(), devULID); ok {
		t.Errorf("orphan device row kept after the expired row was reclaimed")
	}
}

func TestSweepLeavesUnexpiredRowsAlone(t *testing.T) {
	s, clk, _ := newTestStore(t)
	id, _, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})

	clk.t = clk.t.Add(1 * time.Minute) // well under TTL
	s.Sweep(context.Background())
	if _, ok := s.peek(id); !ok {
		t.Errorf("unexpired row removed by Sweep")
	}
}

func TestStartSweepRunsOnInterval(t *testing.T) {
	s, clk, _ := newTestStore(t)
	_, _, _ = s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	clk.t = clk.t.Add(11 * time.Minute)

	s.StartSweep(t.Context(), jobs.NewLocal(), 5*time.Millisecond)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if n, _ := s.Len(context.Background()); n == 0 {
			return // success — sweep ran and dropped the expired row
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("StartSweep did not run within 500ms")
}

// TestBeginRejectsWhenStoreFullAndRecoversAfterExpiry proves the public
// begin surface is bounded (#135): at MaxPending in-flight rows Begin
// returns ErrStoreFull, and once the janitor expires rows the store
// accepts new handshakes again.
func TestBeginRejectsWhenStoreFullAndRecoversAfterExpiry(t *testing.T) {
	s, clk, _ := newTestStore(t)
	challenge := sha256Hex("verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")

	for i := 0; i < MaxPending; i++ {
		if _, _, err := s.Begin(context.Background(), challenge, "flood-device", floodIP(i), BeginOptions{}); err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
	}
	if got, _ := s.Len(context.Background()); got != MaxPending {
		t.Fatalf("Len = %d; want %d", got, MaxPending)
	}
	if _, _, err := s.Begin(context.Background(), challenge, "one-too-many", testIP, BeginOptions{}); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("Begin over cap err = %v; want ErrStoreFull", err)
	}

	// Recovery: once the rows expire, Begin reclaims them inline — no
	// janitor tick required.
	clk.t = clk.t.Add(TTL + time.Minute)
	if _, _, err := s.Begin(context.Background(), challenge, "after-recovery", testIP, BeginOptions{}); err != nil {
		t.Fatalf("Begin after expiry (no explicit Sweep): %v", err)
	}
	if got, _ := s.Len(context.Background()); got != 1 {
		t.Fatalf("post-recovery Len = %d; want 1 (expired rows reclaimed)", got)
	}
}

// TestClaimFreesCapacity: a successful claim deletes the row, so capacity
// also recovers through normal completion, not only TTL expiry.
func TestClaimFreesCapacity(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "verifier-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	challenge := sha256Hex(verifier)

	ids := make([]string, 0, MaxPending)
	for i := 0; i < MaxPending; i++ {
		id, _, err := s.Begin(context.Background(), challenge, "flood-device", floodIP(i), BeginOptions{})
		if err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
		ids = append(ids, id)
	}
	if err := s.MarkReady(context.Background(), ids[0], "u", "d", "tok"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Claim(context.Background(), ids[0], verifier); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Begin(context.Background(), challenge, "after-claim", testIP, BeginOptions{}); err != nil {
		t.Fatalf("Begin after claim freed a row: %v", err)
	}
}

// The confirm page reads a handshake to show what is asking: its device
// name, when and where it started. Lookup never hands out the token.
func TestLookupShowsTheHandshakeWithoutItsToken(t *testing.T) {
	s, clk, _ := newTestStore(t)
	id, _, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})

	got, ok, _ := s.Lookup(context.Background(), id)
	if !ok {
		t.Fatal("Lookup: not found")
	}
	if got.Status != StatusPending || got.DeviceName != "joel-mbp" ||
		got.StartIP != testIP || !got.StartedAt.Equal(clk.t) {
		t.Errorf("Lookup = %+v; want the pending row as begun", got)
	}

	if err := s.MarkReady(context.Background(), id, "u", "d", "secret-token"); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.Lookup(context.Background(), id)
	if got.Status != StatusReady {
		t.Errorf("Status = %v; want StatusReady", got.Status)
	}
	if got.PlaintextToken != "" {
		t.Errorf("Lookup leaked the token %q", got.PlaintextToken)
	}

	if _, ok, _ := s.Lookup(context.Background(), "never-existed"); ok {
		t.Error("Lookup of an unknown id: ok; want not found")
	}
	clk.t = clk.t.Add(TTL)
	if _, ok, _ := s.Lookup(context.Background(), id); ok {
		t.Error("Lookup after expiry: ok; want not found")
	}
}

// One handshake mints one device: a second approval is refused and the
// first token stays the one the CLI claims.
func TestMarkReadyTwiceIsRefused(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	if err := s.MarkReady(context.Background(), id, "u1", "d1", "tok-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkReady(context.Background(), id, "u2", "d2", "tok-2"); !errors.Is(err, ErrNotPending) {
		t.Fatalf("second MarkReady err = %v; want ErrNotPending", err)
	}
	user, tok, err := s.Claim(context.Background(), id, verifier)
	if err != nil || user != "u1" || tok != "tok-1" {
		t.Errorf("Claim = (%q, %q, %v); want the first approval's (u1, tok-1)", user, tok, err)
	}
}

// Deny cancels the handshake: the polling CLI's next claim learns it was
// cancelled (once), and nothing can approve it afterwards.
func TestCancelEndsTheHandshake(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})

	if err := s.Cancel(context.Background(), id); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got, _, _ := s.Lookup(context.Background(), id); got.Status != StatusCancelled {
		t.Errorf("Status = %v; want StatusCancelled", got.Status)
	}
	if err := s.MarkReady(context.Background(), id, "u", "d", "tok"); !errors.Is(err, ErrNotPending) {
		t.Errorf("MarkReady after Cancel err = %v; want ErrNotPending", err)
	}
	if err := s.Cancel(context.Background(), id); !errors.Is(err, ErrNotPending) {
		t.Errorf("second Cancel err = %v; want ErrNotPending", err)
	}
	if _, tok, err := s.Claim(context.Background(), id, verifier); !errors.Is(err, ErrCancelled) || tok != "" {
		t.Errorf("Claim after Cancel = (%q, %v); want ErrCancelled and no token", tok, err)
	}
	if _, _, err := s.Claim(context.Background(), id, verifier); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Claim err = %v; want ErrNotFound", err)
	}
}

// An approved handshake cannot be denied after the fact: the device exists
// and the CLI is about to claim it.
func TestCancelAfterMarkReadyIsRefused(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	if err := s.MarkReady(context.Background(), id, "u", "d", "tok"); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(context.Background(), id); !errors.Is(err, ErrNotPending) {
		t.Errorf("Cancel after MarkReady err = %v; want ErrNotPending", err)
	}
	if _, tok, err := s.Claim(context.Background(), id, verifier); err != nil || tok != "tok" {
		t.Errorf("Claim = (%q, %v); want tok", tok, err)
	}
}

func TestCancelUnknownOrExpiredReturnsErrNotFound(t *testing.T) {
	s, clk, _ := newTestStore(t)
	if err := s.Cancel(context.Background(), "never-existed"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Cancel unknown err = %v; want ErrNotFound", err)
	}
	id, _, _ := s.Begin(context.Background(), sha256Hex("v"), "joel-mbp", testIP, BeginOptions{})
	clk.t = clk.t.Add(TTL)
	if err := s.Cancel(context.Background(), id); !errors.Is(err, ErrNotFound) {
		t.Errorf("Cancel after expiry err = %v; want ErrNotFound", err)
	}
	if err := s.MarkReady(context.Background(), id, "u", "d", "t"); !errors.Is(err, ErrNotFound) {
		t.Errorf("MarkReady after expiry err = %v; want ErrNotFound", err)
	}
}

// Begin is unauthenticated, so one address must not be able to fill the
// store and lock everyone out of gs login. Past MaxPendingPerIP pending
// handshakes from one address, its oldest pending one gives way; other
// addresses keep theirs.
func TestBeginCapsPendingHandshakesPerIP(t *testing.T) {
	s, _, _ := newTestStore(t)
	other, _, err := s.Begin(context.Background(), sha256Hex("v"), "someone-else", "192.0.2.50", BeginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var mine []string
	for i := 0; i < MaxPendingPerIP+3; i++ {
		id, _, err := s.Begin(context.Background(), sha256Hex("v"), "flood", testIP, BeginOptions{})
		if err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
		mine = append(mine, id)
	}
	if got, _ := s.Len(context.Background()); got != MaxPendingPerIP+1 {
		t.Errorf("Len = %d; want %d (the cap for one address, plus the other address's)", got, MaxPendingPerIP+1)
	}
	for i, id := range mine {
		_, ok, _ := s.Lookup(context.Background(), id)
		if want := i >= len(mine)-MaxPendingPerIP; ok != want {
			t.Errorf("handshake #%d present = %v; want %v (newest %d kept)", i, ok, want, MaxPendingPerIP)
		}
	}
	if _, ok, _ := s.Lookup(context.Background(), other); !ok {
		t.Error("another address's handshake was evicted")
	}
}

// An IPv6 client can send from any address in its /64, so the cap counts
// the /64: rotating addresses within it does not get past the cap, and
// another /64 keeps its handshakes.
func TestPerIPCapCountsAnIPv6SlashSixtyFour(t *testing.T) {
	s, _, _ := newTestStore(t)
	other, _, err := s.Begin(context.Background(), sha256Hex("v"), "someone-else", "2001:db8:1:3::1", BeginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxPendingPerIP+3; i++ {
		if _, _, err := s.Begin(context.Background(), sha256Hex("v"), "flood", fmt.Sprintf("2001:db8:1:2::%x", i+1), BeginOptions{}); err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
	}
	if got, _ := s.Len(context.Background()); got != MaxPendingPerIP+1 {
		t.Errorf("Len = %d; want %d (the cap for one /64, plus the other /64's)", got, MaxPendingPerIP+1)
	}
	if _, ok, _ := s.Lookup(context.Background(), other); !ok {
		t.Error("another /64's handshake was evicted")
	}
}

// Only pending handshakes count toward the cap: an approved one waiting
// for its claim holds a device and must not be evicted by new logins from
// the same address.
func TestPerIPCapSkipsApprovedHandshakes(t *testing.T) {
	s, _, _ := newTestStore(t)
	verifier := "v-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	approved, _, _ := s.Begin(context.Background(), sha256Hex(verifier), "joel-mbp", testIP, BeginOptions{})
	if err := s.MarkReady(context.Background(), approved, "u", "d", "tok"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxPendingPerIP+2; i++ {
		if _, _, err := s.Begin(context.Background(), sha256Hex("v"), "flood", testIP, BeginOptions{}); err != nil {
			t.Fatalf("Begin #%d: %v", i, err)
		}
	}
	if _, tok, err := s.Claim(context.Background(), approved, verifier); err != nil || tok != "tok" {
		t.Errorf("Claim of the approved handshake = (%q, %v); want tok", tok, err)
	}
}

// Begin bounds what an anonymous caller can store in a row: a code
// challenge in RFC 7636's alphabet and length, and a short device name.
// What gs sends (sha256 hex of the verifier, the hostname) passes.
func TestBeginBoundsItsInputs(t *testing.T) {
	s, _, _ := newTestStore(t)
	if _, _, err := s.Begin(context.Background(), sha256Hex("verifier"), "joel-mbp.local-gsadmin", testIP, BeginOptions{}); err != nil {
		t.Fatalf("gs's own begin refused: %v", err)
	}
	for name, c := range map[string]string{
		"short":                       strings.Repeat("a", 42),
		"long":                        strings.Repeat("a", 129),
		"outside RFC 7636's alphabet": strings.Repeat("a", 42) + "/",
		"spaces":                      strings.Repeat("a b ", 16),
	} {
		if _, _, err := s.Begin(context.Background(), c, "dev", testIP, BeginOptions{}); err == nil || !strings.Contains(err.Error(), "code_challenge") {
			t.Errorf("challenge %s: err = %v; want a code_challenge refusal", name, err)
		}
	}
	for _, c := range []string{strings.Repeat("a", 43), strings.Repeat("Z", 128), "abc-._~" + strings.Repeat("9", 36)} {
		if _, _, err := s.Begin(context.Background(), c, "dev", testIP+"0", BeginOptions{}); err != nil {
			t.Errorf("challenge %q refused: %v", c, err)
		}
	}
	if _, _, err := s.Begin(context.Background(), sha256Hex("v"), strings.Repeat("d", MaxDeviceNameLen), "198.51.100.1", BeginOptions{}); err != nil {
		t.Errorf("device name at the cap refused: %v", err)
	}
	if _, _, err := s.Begin(context.Background(), sha256Hex("v"), strings.Repeat("d", MaxDeviceNameLen+1), "198.51.100.1", BeginOptions{}); err == nil || !strings.Contains(err.Error(), "device_name") {
		t.Errorf("device name over the cap: err = %v; want a device_name refusal", err)
	}
}

func TestEvictedCountsPerAddressEvictions(t *testing.T) {
	s, _, _ := newTestStore(t)
	for range MaxPendingPerIP + 3 {
		if _, _, err := s.Begin(context.Background(), sha256Hex("v"), "dev", testIP, BeginOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.Evicted(); got != 3 {
		t.Errorf("Evicted = %d; want 3", got)
	}
}
