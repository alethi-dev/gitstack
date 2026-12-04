package local

import (
	"errors"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A commit authored "Name <>" names no one the CLA gate can hold to an
// agreement: reading the land's author emails refuses it.
func TestAuthorEmailsRefusesAnEmptyEmail(t *testing.T) {
	r, err := gogit.Init(memory.NewStorage(), nil)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(email string) string {
		t.Helper()
		obj := r.Storer.NewEncodedObject()
		sig := object.Signature{Name: "Someone", Email: email, When: time.Unix(1700000000, 0)}
		c := &object.Commit{Author: sig, Committer: sig, Message: "x", TreeHash: plumbing.ZeroHash}
		if err := c.Encode(obj); err != nil {
			t.Fatal(err)
		}
		h, err := r.Storer.SetEncodedObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	good, empty := commit("Eve@Example.com "), commit("")
	rev := func(shas ...string) *store.Review {
		return &store.Review{ReviewID: "R1", Patchsets: []store.Patchset{{Num: 1, CommitSHAs: shas}}}
	}
	if got, err := authorEmails(r, rev(good)); err != nil || len(got) != 1 || got[0] != "eve@example.com" {
		t.Fatalf("authorEmails = %v, %v; want [eve@example.com]", got, err)
	}
	if _, err := authorEmails(r, rev(good, empty)); !errors.Is(err, gitserver.ErrEmptyAuthorEmail) {
		t.Fatalf("authorEmails with a <> author = %v; want ErrEmptyAuthorEmail", err)
	}
}
