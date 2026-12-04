package email

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSendInviteSuccess(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e_123"}`))
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL))
	if err := c.SendInvite(context.Background(), testInvite()); err != nil {
		t.Fatalf("SendInvite: %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
}

func TestSendInviteRenderErrorIsSynchronous(t *testing.T) {
	c := New("re_test_key", "GitStack <notifications@gitstack.sh>")
	inv := testInvite()
	inv.InviteURL = ""
	if err := c.SendInvite(context.Background(), inv); err == nil {
		t.Error("want render error")
	}
}

func TestSendInviteAsyncReportsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e_123"}`))
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL))
	got := make(chan error, 1)
	c.SendInviteAsync(testInvite(), func(err error) { got <- err })
	select {
	case err := <-got:
		if err != nil {
			t.Errorf("done(err) = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("done callback never fired")
	}
}

func TestSendInviteAsyncReportsFailureWithoutPropagating(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"domain not verified"}`))
	}))
	defer srv.Close()
	buf := captureLogs(t)

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>",
		WithEndpoint(srv.URL), WithBackoffBase(time.Millisecond))
	got := make(chan error, 1)
	// The call itself must not block or return an error: invite creation
	// has already committed by the time delivery is attempted.
	c.SendInviteAsync(testInvite(), func(err error) { got <- err })
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("done(err) = nil, want send failure")
		}
		if !strings.Contains(err.Error(), "domain not verified") {
			t.Errorf("done err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("done callback never fired")
	}
	logged := buf.String()
	if !strings.Contains(logged, "invite send failed") {
		t.Errorf("failure not logged:\n%s", logged)
	}
	// An Error line reaches PostHog with its attributes: no address.
	if to := testInvite().RecipientEmail; strings.Contains(logged, to) {
		t.Errorf("the failure log names the recipient %s:\n%s", to, logged)
	}
}

func TestSendInviteAsyncNilCallback(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"e_123"}`))
		close(done)
	}))
	defer srv.Close()

	c := New("re_test_key", "GitStack <notifications@gitstack.sh>", WithEndpoint(srv.URL))
	c.SendInviteAsync(testInvite(), nil) // must not panic
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("send never reached the server")
	}
}
