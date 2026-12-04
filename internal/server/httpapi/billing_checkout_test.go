package httpapi

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// StartCheckout's success path against the live Stripe API is exercised as
// manual QA in test mode -- see the billing package's checkout_test.go for
// the unit-testable pieces (params construction, disabled/unconfigured
// errors). The first tests below cover the two ways StartCheckout must fail
// closed before any network call: no client wired at all, and a client wired
// but disabled. The rest drive startCheckoutWith through a fake Stripe
// surface to pin the one-open-session-per-namespace rule.

func TestStartCheckout_NoBillingClient(t *testing.T) {
	t.Parallel()
	s := &Server{cfg: &config.Config{}}
	_, err := s.StartCheckout(context.Background(), "acme", "ulid-1", "a@example.com", "monthly", 1)
	if !errors.Is(err, ErrBillingUnavailable) {
		t.Fatalf("err = %v; want ErrBillingUnavailable", err)
	}
}

func TestStartCheckout_BillingDisabled(t *testing.T) {
	t.Parallel()
	s := &Server{
		cfg:     &config.Config{},
		billing: billing.NewClient(config.StripeConfig{}), // no secret key -> disabled
	}
	_, err := s.StartCheckout(context.Background(), "acme", "ulid-1", "a@example.com", "monthly", 1)
	if !errors.Is(err, ErrBillingUnavailable) {
		t.Fatalf("err = %v; want ErrBillingUnavailable", err)
	}
}

// fakeCheckoutAPI is a scriptable checkoutAPI: CreateCheckoutSession hands
// out cs_1, cs_2, ... in order, and ExpireCheckoutSession answers from
// expireErrs (nil when a session is not listed) and records every call.
type fakeCheckoutAPI struct {
	created    int
	expireErrs map[string]error
	expired    []string
}

func (f *fakeCheckoutAPI) EnsureCustomer(context.Context, string, string) (string, error) {
	return "cus_1", nil
}

func (f *fakeCheckoutAPI) CreateCheckoutSession(context.Context, billing.CheckoutParams) (billing.CheckoutSession, error) {
	f.created++
	id := fmt.Sprintf("cs_%d", f.created)
	return billing.CheckoutSession{ID: id, URL: "https://checkout.example/" + id}, nil
}

func (f *fakeCheckoutAPI) ExpireCheckoutSession(_ context.Context, id string) error {
	f.expired = append(f.expired, id)
	return f.expireErrs[id]
}

// A namespace has at most one payable Checkout Session: each new checkout
// expires the one it supersedes, so two tabs (or two org admins) can never
// both pay. When the superseded session turns out to be paid already, the
// new one is abandoned and the caller is sent to the already-paid path; when
// it cannot be expired for any other reason, the new one is abandoned and
// the old one stays recorded so the next attempt retries it.
func TestStartCheckoutSupersedesOpenSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		expireErr    error // answer for the superseded cs_1
		wantErr      error
		wantURL      string
		wantExpired  []string
		wantRecorded string
	}{
		{
			name:         "superseded session is expired",
			wantURL:      "https://checkout.example/cs_2",
			wantExpired:  []string{"cs_1"},
			wantRecorded: "cs_2",
		},
		{
			name:         "superseded session already paid",
			expireErr:    billing.ErrCheckoutSessionCompleted,
			wantErr:      ErrCheckoutAlreadyPaid,
			wantExpired:  []string{"cs_1", "cs_2"},
			wantRecorded: "",
		},
		{
			name:         "superseded session cannot be expired",
			expireErr:    errors.New("stripe unreachable"),
			wantErr:      errors.New("any"),
			wantExpired:  []string{"cs_1", "cs_2"},
			wantRecorded: "cs_1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := billing.NewStore(dbtest.Open(t))
			s := &Server{cfg: &config.Config{}, billingStore: store}
			api := &fakeCheckoutAPI{expireErrs: map[string]error{"cs_1": tc.expireErr}}

			// The first checkout has nothing to supersede.
			first, err := s.startCheckoutWith(ctx, api, "acme", "ulid-1", "a@example.com", "monthly", 1)
			if err != nil || first != "https://checkout.example/cs_1" || len(api.expired) != 0 {
				t.Fatalf("first checkout = %q, %v, expired %v; want cs_1, no expiries", first, err, api.expired)
			}

			got, err := s.startCheckoutWith(ctx, api, "acme", "ulid-2", "b@example.com", "monthly", 1)
			switch {
			case tc.wantErr == nil && err != nil:
				t.Fatalf("second checkout err = %v; want nil", err)
			case tc.wantErr != nil && err == nil:
				t.Fatalf("second checkout = %q; want an error", got)
			case errors.Is(tc.wantErr, ErrCheckoutAlreadyPaid) && !errors.Is(err, ErrCheckoutAlreadyPaid):
				t.Fatalf("second checkout err = %v; want ErrCheckoutAlreadyPaid", err)
			}
			if got != tc.wantURL {
				t.Errorf("second checkout URL = %q; want %q", got, tc.wantURL)
			}
			if fmt.Sprint(api.expired) != fmt.Sprint(tc.wantExpired) {
				t.Errorf("expired = %v; want %v", api.expired, tc.wantExpired)
			}
			if rec, err := store.CheckoutSession(ctx, "acme"); err != nil || rec != tc.wantRecorded {
				t.Errorf("recorded session = %q, %v; want %q", rec, err, tc.wantRecorded)
			}
		})
	}
}

// An already-expired predecessor is not a reason to refuse: the fake models
// ExpireCheckoutSession's contract (expired reads as success), so a stale
// record from an abandoned tab never blocks a new checkout.
func TestStartCheckoutIgnoresStaleRecordedSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := billing.NewStore(dbtest.Open(t))
	if _, err := store.SwapCheckoutSession(ctx, "acme", "cs_old"); err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: &config.Config{}, billingStore: store}
	api := &fakeCheckoutAPI{}
	got, err := s.startCheckoutWith(ctx, api, "acme", "ulid-1", "a@example.com", "annual", 1)
	if err != nil || got != "https://checkout.example/cs_1" {
		t.Fatalf("checkout = %q, %v; want cs_1", got, err)
	}
	if fmt.Sprint(api.expired) != "[cs_old]" {
		t.Errorf("expired = %v; want [cs_old]", api.expired)
	}
}
