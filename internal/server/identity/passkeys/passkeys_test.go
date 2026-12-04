package passkeys

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/descope/virtualwebauthn"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	testURL    = "https://gitstack.example:8443"
	testRPID   = "gitstack.example"
	testOrigin = "https://gitstack.example:8443"
	aliceULID  = "01JBX7T2N9Q4S8V6W3Y5Z0A1B2"
	bobULID    = "01JBX7T2N9Q4S8V6W3Y5Z0A1B3"
	testClient = "203.0.113.7"
)

// clock is a settable ceremony-store clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newRP(t *testing.T) (*RelyingParty, *clock) {
	t.Helper()
	clk := &clock{t: time.Now()}
	rp, err := New(testURL, "GitStack", clk.now)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return rp, clk
}

func account(t *testing.T, ulidStr, handle string) Account {
	t.Helper()
	id, err := UserID(ulidStr)
	if err != nil {
		t.Fatalf("UserID: %v", err)
	}
	return Account{ID: id, Name: handle, DisplayName: strings.ToUpper(handle)}
}

// browser is a virtual authenticator, the passkeys it holds, and the
// origin and RP ID it claims (the real ones unless a test lies).
type browser struct {
	rp   virtualwebauthn.RelyingParty
	auth virtualwebauthn.Authenticator
}

func newBrowser() *browser {
	return &browser{
		rp:   virtualwebauthn.RelyingParty{ID: testRPID, Name: "GitStack", Origin: testOrigin},
		auth: virtualwebauthn.NewAuthenticator(),
	}
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// create answers registration options with a new credential, as
// navigator.credentials.create would.
func (b *browser) create(t *testing.T, opts *protocol.CredentialCreation) (virtualwebauthn.Credential, string) {
	t.Helper()
	parsed, err := virtualwebauthn.ParseAttestationOptions(jsonString(t, opts))
	if err != nil {
		t.Fatalf("parse attestation options: %v", err)
	}
	cred := virtualwebauthn.NewCredential(virtualwebauthn.KeyTypeEC2)
	return cred, virtualwebauthn.CreateAttestationResponse(b.rp, b.auth, cred, *parsed)
}

// get answers sign-in options with cred, as navigator.credentials.get
// would.
func (b *browser) get(t *testing.T, opts *protocol.CredentialAssertion, cred virtualwebauthn.Credential) string {
	t.Helper()
	parsed, err := virtualwebauthn.ParseAssertionOptions(jsonString(t, opts))
	if err != nil {
		t.Fatalf("parse assertion options: %v", err)
	}
	return virtualwebauthn.CreateAssertionResponse(b.rp, b.auth, cred, *parsed)
}

// register adds a passkey to acct through a full ceremony and returns it
// in both forms.
func register(t *testing.T, rp *RelyingParty, b *browser, acct *Account) virtualwebauthn.Credential {
	t.Helper()
	opts, key, err := rp.BeginRegistration(context.Background(), *acct)
	if err != nil {
		t.Fatalf("BeginRegistration: %v", err)
	}
	vcred, resp := b.create(t, opts)
	cred, err := rp.FinishRegistration(context.Background(), key, *acct, strings.NewReader(resp))
	if err != nil {
		t.Fatalf("FinishRegistration: %v", err)
	}
	acct.Credentials = append(acct.Credentials, *cred)
	b.auth.Options.UserHandle = acct.ID
	b.auth.AddCredential(vcred)
	return vcred
}

// lookupIn finds credentials among accts, as the identities store would.
func lookupIn(accts ...Account) Lookup {
	return func(credID, _ []byte) (Account, error) {
		for _, a := range accts {
			for _, c := range a.Credentials {
				if bytes.Equal(c.ID, credID) {
					return a, nil
				}
			}
		}
		return Account{}, ErrUnknownCredential
	}
}

func TestCheck(t *testing.T) {
	cases := []struct {
		url        string
		wantErr    error
		id, origin string
	}{
		{"https://gitstack.sh", nil, "gitstack.sh", "https://gitstack.sh"},
		{"https://GitStack.SH/", nil, "gitstack.sh", "https://gitstack.sh"},
		{"https://gitstack.example:8443", nil, "gitstack.example", "https://gitstack.example:8443"},
		{"https://gitstack.sh:443", nil, "gitstack.sh", "https://gitstack.sh"},
		{"http://localhost:80", nil, "localhost", "http://localhost"},
		{"https://xn--bcher-kva.example", nil, "xn--bcher-kva.example", "https://xn--bcher-kva.example"},
		{"https://bücher.example", ErrNonASCIIHost, "", ""},
		{"http://localhost:20001", nil, "localhost", "http://localhost:20001"},
		{"https://localhost:20001", nil, "localhost", "https://localhost:20001"},
		{"", ErrNoPublicURL, "", ""},
		{"http://gitstack.sh", ErrInsecureOrigin, "", ""},
		{"http://gitstack.local:3000", ErrInsecureOrigin, "", ""},
		{"https://127.0.0.1:20001", ErrIPHost, "", ""},
		{"http://127.0.0.1:20001", ErrIPHost, "", ""},
		{"https://[::1]:443", ErrIPHost, "", ""},
		{"https://192.168.1.20", ErrIPHost, "", ""},
	}
	for _, c := range cases {
		err := Check(c.url)
		if c.wantErr != nil {
			if !errors.Is(err, c.wantErr) {
				t.Errorf("Check(%q) = %v, want %v", c.url, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("Check(%q) = %v, want nil", c.url, err)
			continue
		}
		rp, err := New(c.url, "GitStack", time.Now)
		if err != nil {
			t.Fatalf("New(%q): %v", c.url, err)
		}
		if rp.ID() != c.id || rp.Origin() != c.origin {
			t.Errorf("New(%q) = id %q origin %q, want %q %q", c.url, rp.ID(), rp.Origin(), c.id, c.origin)
		}
	}
	if err := Check("https://alice@gitstack.sh"); err == nil {
		t.Error("Check accepted a public URL with userinfo")
	}
}

func TestRegistrationOptions(t *testing.T) {
	rp, _ := newRP(t)
	b := newBrowser()
	alice := account(t, aliceULID, "alice")
	register(t, rp, b, &alice)

	opts, _, err := rp.BeginRegistration(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	o := opts.Response
	if o.RelyingParty.ID != testRPID {
		t.Errorf("rp id = %q", o.RelyingParty.ID)
	}
	if o.Attestation != protocol.PreferNoAttestation {
		t.Errorf("attestation = %q, want none", o.Attestation)
	}
	sel := o.AuthenticatorSelection
	if sel.ResidentKey != protocol.ResidentKeyRequirementRequired || sel.UserVerification != protocol.VerificationRequired {
		t.Errorf("authenticator selection = %+v, want resident key and user verification required", sel)
	}
	if got := o.User.ID.(protocol.URLEncodedBase64); !bytes.Equal(got, alice.ID) {
		t.Errorf("user id = %x, want the ULID bytes %x", got, alice.ID)
	}
	if len(o.CredentialExcludeList) != 1 || !bytes.Equal(o.CredentialExcludeList[0].CredentialID, alice.Credentials[0].ID) {
		t.Errorf("exclude list = %+v, want alice's one passkey", o.CredentialExcludeList)
	}
}

func TestRegisterThenSignIn(t *testing.T) {
	rp, _ := newRP(t)
	b := newBrowser()
	alice := account(t, aliceULID, "alice")
	vcred := register(t, rp, b, &alice)
	bob := account(t, bobULID, "bob")
	register(t, rp, newBrowser(), &bob)

	opts, key, err := rp.BeginSignIn(context.Background(), testClient)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Response.AllowedCredentials) != 0 {
		t.Errorf("sign-in names credentials %+v; a discoverable sign-in names none", opts.Response.AllowedCredentials)
	}
	if opts.Response.UserVerification != protocol.VerificationRequired {
		t.Errorf("sign-in user verification = %q, want required", opts.Response.UserVerification)
	}
	vcred.Counter = 1
	got, cred, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(b.get(t, opts, vcred)), lookupIn(alice, bob))
	if err != nil {
		t.Fatalf("FinishSignIn: %v", err)
	}
	if !bytes.Equal(got.ID, alice.ID) {
		t.Errorf("signed in %q, want alice", got.Name)
	}
	if cred.Authenticator.SignCount != 1 {
		t.Errorf("sign count = %d, want 1", cred.Authenticator.SignCount)
	}
	if u, err := UserULID(got.ID); err != nil || u != aliceULID {
		t.Errorf("UserULID = %q, %v", u, err)
	}
}

func TestFinishRegistrationRefusals(t *testing.T) {
	alice := account(t, aliceULID, "alice")
	bob := account(t, bobULID, "bob")

	cases := []struct {
		name    string
		browser func(*browser)
		finish  Account
		want    error
		// wantMsg is in the error when it fails for the stated reason.
		wantMsg string
	}{
		{"another account finishes", nil, bob, ErrWrongUser, "another account"},
		{"wrong origin", func(b *browser) { b.rp.Origin = "https://evil.example" }, alice, ErrVerify, "validating origin"},
		{"sibling subdomain claiming our origin's RP ID", func(b *browser) { b.rp.Origin = "https://evil.gitstack.example" }, alice, ErrVerify, "validating origin"},
		{"wrong RP ID", func(b *browser) { b.rp.ID = "evil.example" }, alice, ErrVerify, "RP Hash mismatch"},
		{"user not verified", func(b *browser) { b.auth.Options.UserNotVerified = true }, alice, ErrVerify, "User verification required"},
		{"user not present", func(b *browser) { b.auth.Options.UserNotPresent = true }, alice, ErrVerify, "User presence required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rp, _ := newRP(t)
			b := newBrowser()
			if c.browser != nil {
				c.browser(b)
			}
			opts, key, err := rp.BeginRegistration(context.Background(), alice)
			if err != nil {
				t.Fatal(err)
			}
			_, resp := b.create(t, opts)
			_, err = rp.FinishRegistration(context.Background(), key, c.finish, strings.NewReader(resp))
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.wantMsg) {
				t.Fatalf("FinishRegistration = %v, want %v saying %q", err, c.want, c.wantMsg)
			}
		})
	}
}

func TestFinishSignInRefusals(t *testing.T) {
	cases := []struct {
		name    string
		browser func(*browser)
		lookup  func(alice, bob Account) Lookup
		want    error
		wantMsg string
	}{
		{"wrong origin", func(b *browser) { b.rp.Origin = "https://evil.example" }, nil, ErrVerify, "validating origin"},
		{"wrong RP ID", func(b *browser) { b.rp.ID = "evil.example" }, nil, ErrVerify, "RP Hash mismatch"},
		{"user not verified", func(b *browser) { b.auth.Options.UserNotVerified = true }, nil, ErrVerify, "User verification required"},
		{"user not present", func(b *browser) { b.auth.Options.UserNotPresent = true }, nil, ErrVerify, "User presence required"},
		{"no account holds the credential", nil, func(_, bob Account) Lookup { return lookupIn(bob) }, ErrUnknownCredential, "not recognized"},
		{"the store finds it under another account", nil, func(_, bob Account) Lookup {
			return func(_, _ []byte) (Account, error) { return bob, nil }
		}, ErrUnknownCredential, "not recognized"},
		{"user handle names another account", func(b *browser) {
			b.auth.Options.UserHandle, _ = UserID(bobULID)
		}, nil, ErrUnknownCredential, "not recognized"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rp, _ := newRP(t)
			b := newBrowser()
			alice := account(t, aliceULID, "alice")
			vcred := register(t, rp, b, &alice)
			bob := account(t, bobULID, "bob")
			register(t, rp, newBrowser(), &bob)
			if c.browser != nil {
				c.browser(b)
			}
			lookup := lookupIn(alice, bob)
			if c.lookup != nil {
				lookup = c.lookup(alice, bob)
			}
			opts, key, err := rp.BeginSignIn(context.Background(), testClient)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = rp.FinishSignIn(context.Background(), key, strings.NewReader(b.get(t, opts, vcred)), lookup)
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.wantMsg) {
				t.Fatalf("FinishSignIn = %v, want %v saying %q", err, c.want, c.wantMsg)
			}
		})
	}
}

func TestCloneWarningRefusesSignIn(t *testing.T) {
	rp, _ := newRP(t)
	b := newBrowser()
	alice := account(t, aliceULID, "alice")
	vcred := register(t, rp, b, &alice)
	alice.Credentials[0].Authenticator.SignCount = 10
	vcred.Counter = 4 // a copy of the key that has signed fewer times

	opts, key, err := rp.BeginSignIn(context.Background(), testClient)
	if err != nil {
		t.Fatal(err)
	}
	acct, cred, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(b.get(t, opts, vcred)), lookupIn(alice))
	if !errors.Is(err, ErrCloneWarning) {
		t.Fatalf("FinishSignIn = %v, want ErrCloneWarning", err)
	}
	// The refusal says whose passkey it was and hands back the credential
	// marked, for the caller to store the lock.
	if !bytes.Equal(acct.ID, alice.ID) || cred == nil || !Locked(*cred) {
		t.Fatalf("clone refusal: account %x, credential %+v; want alice's, locked", acct.ID, cred)
	}
	if cred.Authenticator.SignCount != 10 {
		t.Errorf("stored counter moved to %d on a refusal", cred.Authenticator.SignCount)
	}
}

func TestSignup(t *testing.T) {
	rp, _ := newRP(t)
	b := newBrowser()
	carol := account(t, aliceULID, "carol")

	opts, key, err := rp.BeginSignup(context.Background(), carol, testClient)
	if err != nil {
		t.Fatalf("BeginSignup: %v", err)
	}
	if opts.Response.AuthenticatorSelection.ResidentKey != protocol.ResidentKeyRequirementRequired {
		t.Errorf("signup resident key = %q", opts.Response.AuthenticatorSelection.ResidentKey)
	}
	vcred, resp := b.create(t, opts)
	got, cred, err := rp.FinishSignup(context.Background(), key, strings.NewReader(resp))
	if err != nil {
		t.Fatalf("FinishSignup: %v", err)
	}
	if !bytes.Equal(got.ID, carol.ID) || got.Name != "carol" || cred == nil {
		t.Fatalf("FinishSignup = %+v, %v; want carol's account and a credential", got, cred)
	}
	if !bytes.Equal(cred.ID, vcred.ID) {
		t.Errorf("credential id = %x, want the authenticator's %x", cred.ID, vcred.ID)
	}
	if _, _, err := rp.FinishSignup(context.Background(), key, strings.NewReader(resp)); !errors.Is(err, ErrCeremonyUnknown) {
		t.Errorf("replayed signup = %v, want ErrCeremonyUnknown", err)
	}

	t.Run("needs a client key and no passkeys", func(t *testing.T) {
		if _, _, err := rp.BeginSignup(context.Background(), carol, ""); err == nil {
			t.Error("BeginSignup with no client key succeeded")
		}
		withCred := carol
		withCred.Credentials = []webauthn.Credential{*cred}
		if _, _, err := rp.BeginSignup(context.Background(), withCred, testClient); err == nil {
			t.Error("BeginSignup for an account with a passkey succeeded")
		}
	})
	t.Run("a signup key finishes nothing else", func(t *testing.T) {
		_, key, err := rp.BeginSignup(context.Background(), carol, testClient)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rp.FinishRegistration(context.Background(), key, carol, strings.NewReader(resp)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Errorf("FinishRegistration with a signup key = %v, want ErrCeremonyUnknown", err)
		}
		if _, _, err := rp.FinishSignup(context.Background(), key, strings.NewReader(resp)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Errorf("the misused key still finished a signup: %v", err)
		}
		_, regKey, err := rp.BeginRegistration(context.Background(), carol)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := rp.FinishSignup(context.Background(), regKey, strings.NewReader(resp)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Errorf("FinishSignup with a registration key = %v, want ErrCeremonyUnknown", err)
		}
	})
	t.Run("counts against the client's sign-ins", func(t *testing.T) {
		before := rp.Evicted()
		for i := 0; i < MaxSignInsPerClient+1; i++ {
			if _, _, err := rp.BeginSignup(context.Background(), carol, "198.51.100.9"); err != nil {
				t.Fatal(err)
			}
		}
		if got := rp.Evicted() - before; got != 1 {
			t.Errorf("evicted %d signups past the client's cap, want 1", got)
		}
	})
}

func TestCeremonyKeys(t *testing.T) {
	rp, clk := newRP(t)
	b := newBrowser()
	alice := account(t, aliceULID, "alice")
	vcred := register(t, rp, b, &alice)

	t.Run("a key finishes one ceremony", func(t *testing.T) {
		opts, key, err := rp.BeginSignIn(context.Background(), testClient)
		if err != nil {
			t.Fatal(err)
		}
		resp := b.get(t, opts, vcred)
		if _, _, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(resp), lookupIn(alice)); err != nil {
			t.Fatalf("first finish: %v", err)
		}
		if _, _, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(resp), lookupIn(alice)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("replayed finish = %v, want ErrCeremonyUnknown", err)
		}
	})
	t.Run("an unknown key", func(t *testing.T) {
		if _, _, err := rp.FinishSignIn(context.Background(), "nope", strings.NewReader("{}"), lookupIn(alice)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("FinishSignIn = %v, want ErrCeremonyUnknown", err)
		}
		if _, err := rp.FinishRegistration(context.Background(), "", alice, strings.NewReader("{}")); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("FinishRegistration = %v, want ErrCeremonyUnknown", err)
		}
	})
	t.Run("a key of another kind finishes nothing", func(t *testing.T) {
		_, key, err := rp.BeginRegistration(context.Background(), alice)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := rp.FinishSignIn(context.Background(), key, strings.NewReader("{}"), lookupIn(alice)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("FinishSignIn with a registration key = %v, want ErrCeremonyUnknown", err)
		}
		if _, err := rp.FinishRegistration(context.Background(), key, alice, strings.NewReader("{}")); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("the misused key still finished a registration: %v", err)
		}
	})
	t.Run("a ceremony expires", func(t *testing.T) {
		opts, key, err := rp.BeginSignIn(context.Background(), testClient)
		if err != nil {
			t.Fatal(err)
		}
		clk.add(CeremonyTTL + time.Second)
		if _, _, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(b.get(t, opts, vcred)), lookupIn(alice)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("FinishSignIn after expiry = %v, want ErrCeremonyUnknown", err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		opts, key, err := rp.BeginSignIn(context.Background(), testClient)
		if err != nil {
			t.Fatal(err)
		}
		rp.Cancel(context.Background(), key)
		if _, _, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(b.get(t, opts, vcred)), lookupIn(alice)); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("FinishSignIn after Cancel = %v, want ErrCeremonyUnknown", err)
		}
	})
	t.Run("a malformed response", func(t *testing.T) {
		_, key, err := rp.BeginSignIn(context.Background(), testClient)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(`{"id":`), lookupIn(alice)); !errors.Is(err, ErrVerify) {
			t.Fatalf("FinishSignIn = %v, want ErrVerify", err)
		}
	})
}

func TestCounterZeroAuthenticatorSignsInRepeatedly(t *testing.T) {
	// Synced passkeys report a signature counter of 0 on every use; that
	// is not a clone.
	rp, _ := newRP(t)
	b := newBrowser()
	alice := account(t, aliceULID, "alice")
	vcred := register(t, rp, b, &alice)
	for i := range 3 {
		opts, key, err := rp.BeginSignIn(context.Background(), testClient)
		if err != nil {
			t.Fatal(err)
		}
		_, cred, err := rp.FinishSignIn(context.Background(), key, strings.NewReader(b.get(t, opts, vcred)), lookupIn(alice))
		if err != nil {
			t.Fatalf("sign-in %d: %v", i, err)
		}
		if cred.Authenticator.SignCount != 0 || cred.Authenticator.CloneWarning {
			t.Fatalf("sign-in %d: counter %d, clone warning %v", i, cred.Authenticator.SignCount, cred.Authenticator.CloneWarning)
		}
		alice.Credentials[0] = *cred
	}
}

func TestCeremonyCaps(t *testing.T) {
	t.Run("one client's sign-ins cancel its own oldest", func(t *testing.T) {
		rp, _ := newRP(t)
		var keys []string
		for range MaxSignInsPerClient + 1 {
			_, key, err := rp.BeginSignIn(context.Background(), testClient)
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, key)
		}
		if _, _, err := rp.FinishSignIn(context.Background(), keys[0], strings.NewReader("{}"), nil); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("the client's oldest sign-in = %v, want it cancelled", err)
		}
		if _, _, err := rp.FinishSignIn(context.Background(), keys[1], strings.NewReader("{}"), nil); !errors.Is(err, ErrVerify) {
			t.Fatalf("the client's second sign-in = %v, want it live (ErrVerify on a bad body)", err)
		}
		if _, _, err := rp.BeginSignIn(context.Background(), ""); err == nil {
			t.Fatal("a sign-in began with no client key")
		}
	})
	t.Run("a full sign-in store refuses, and accounts still register", func(t *testing.T) {
		rp, _ := newRP(t)
		for i := range MaxSignInCeremonies {
			if _, _, err := rp.BeginSignIn(context.Background(), fmt.Sprintf("client-%d", i/MaxSignInsPerClient)); err != nil {
				t.Fatalf("begin %d: %v", i, err)
			}
		}
		if _, _, err := rp.BeginSignIn(context.Background(), "one-more-client"); !errors.Is(err, ErrBusy) {
			t.Fatalf("a sign-in past the cap = %v, want ErrBusy", err)
		}
		alice := account(t, aliceULID, "alice")
		register(t, rp, newBrowser(), &alice)
		if _, _, err := rp.BeginReauth(context.Background(), alice); err != nil {
			t.Fatalf("re-authentication with the sign-in store full: %v", err)
		}
	})
	t.Run("one account's ceremonies cancel its own oldest", func(t *testing.T) {
		rp, _ := newRP(t)
		alice := account(t, aliceULID, "alice")
		var keys []string
		for range MaxCeremoniesPerAccount + 1 {
			_, key, err := rp.BeginRegistration(context.Background(), alice)
			if err != nil {
				t.Fatal(err)
			}
			keys = append(keys, key)
		}
		if _, err := rp.FinishRegistration(context.Background(), keys[0], alice, strings.NewReader("{}")); !errors.Is(err, ErrCeremonyUnknown) {
			t.Fatalf("alice's oldest registration = %v, want it cancelled", err)
		}
		bob := account(t, bobULID, "bob")
		if _, _, err := rp.BeginRegistration(context.Background(), bob); err != nil {
			t.Fatalf("bob cannot register while alice is at her cap: %v", err)
		}
	})
}

func TestNilClock(t *testing.T) {
	rp, err := New(testURL, "GitStack", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rp.BeginSignIn(context.Background(), testClient); err != nil {
		t.Fatalf("BeginSignIn with the default clock: %v", err)
	}
}

func TestReauth(t *testing.T) {
	rp, _ := newRP(t)
	ab := newBrowser()
	alice := account(t, aliceULID, "alice")
	aliceCred := register(t, rp, ab, &alice)
	bb := newBrowser()
	bob := account(t, bobULID, "bob")
	bobCred := register(t, rp, bb, &bob)

	opts, key, err := rp.BeginReauth(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(opts.Response.AllowedCredentials); n != 1 {
		t.Fatalf("re-authentication allows %d credentials, want alice's 1", n)
	}
	aliceCred.Counter = 1
	if _, err := rp.FinishReauth(context.Background(), key, alice, strings.NewReader(ab.get(t, opts, aliceCred))); err != nil {
		t.Fatalf("FinishReauth with alice's passkey: %v", err)
	}

	// Bob's passkey cannot re-authenticate alice's session.
	opts, key, err = rp.BeginReauth(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	bobCred.Counter = 1
	if _, err := rp.FinishReauth(context.Background(), key, alice, strings.NewReader(bb.get(t, opts, bobCred))); !errors.Is(err, ErrVerify) ||
		!strings.Contains(err.Error(), "not owned by the user") {
		t.Fatalf("FinishReauth with bob's passkey = %v, want ErrVerify for a credential alice does not own", err)
	}

	// Nor can a ceremony begun for alice finish as bob.
	_, key, err = rp.BeginReauth(context.Background(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rp.FinishReauth(context.Background(), key, bob, strings.NewReader("{}")); !errors.Is(err, ErrWrongUser) {
		t.Fatalf("FinishReauth as bob = %v, want ErrWrongUser", err)
	}

	if _, _, err := rp.BeginReauth(context.Background(), account(t, bobULID, "bob")); !errors.Is(err, ErrUnknownCredential) {
		t.Fatalf("BeginReauth with no passkeys = %v, want ErrUnknownCredential", err)
	}
}

func TestUsable(t *testing.T) {
	rp, _ := newRP(t)
	if !rp.Usable(testRPID) {
		t.Error("a passkey for this RP ID is not usable")
	}
	if rp.Usable("old.example") {
		t.Error("a passkey for another host is usable")
	}
}

func TestEncodeDecode(t *testing.T) {
	rp, _ := newRP(t)
	alice := account(t, aliceULID, "alice")
	register(t, rp, newBrowser(), &alice)
	s, err := Encode(alice.Credentials[0])
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.ID, alice.Credentials[0].ID) || !bytes.Equal(got.PublicKey, alice.Credentials[0].PublicKey) {
		t.Errorf("round trip changed the credential")
	}
	for _, bad := range []string{"", "{", "{}", `{"id":"AAAA"}`} {
		if _, err := Decode(bad); err == nil {
			t.Errorf("Decode(%q) succeeded", bad)
		}
	}
	if Subject([]byte{0xfb, 0xff}) != "-_8" {
		t.Errorf("Subject is not unpadded base64url: %q", Subject([]byte{0xfb, 0xff}))
	}
}

func TestUserID(t *testing.T) {
	id, err := UserID(aliceULID)
	if err != nil || len(id) != 16 {
		t.Fatalf("UserID = %x, %v; want 16 bytes", id, err)
	}
	if _, err := UserID("alice"); err == nil {
		t.Error("UserID accepted a handle")
	}
	if _, err := UserULID([]byte("short")); err == nil {
		t.Error("UserULID accepted 5 bytes")
	}
}

var _ webauthn.User = Account{}

// A shared ceremony store keeps a ceremony as JSON: every field comes
// back, so a ceremony begun on one server finishes on another.
func TestCeremonyJSONRoundTrip(t *testing.T) {
	rp, err := New("https://gitstack.example", "GitStack", nil)
	if err != nil {
		t.Fatal(err)
	}
	acct := Account{ID: []byte("0123456789abcdef"), Name: "joel"}
	_, session, err := rp.wa.BeginRegistration(acct)
	if err != nil {
		t.Fatal(err)
	}
	in := ceremony{kind: kindSignup, group: "198.51.100.7", session: *session, account: acct}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out ceremony
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.kind != in.kind || out.group != in.group || out.session.Challenge != in.session.Challenge ||
		!bytes.Equal(out.session.UserID, in.session.UserID) || !out.session.Expires.Equal(in.session.Expires) ||
		!bytes.Equal(out.account.ID, acct.ID) || out.account.Name != acct.Name {
		t.Fatalf("round trip = %+v; want %+v", out, in)
	}
}
