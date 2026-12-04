// Package releasetest makes throwaway release keys, key lists and a fake
// release repo for tests of code that trusts releases through
// internal/releasetrust. Nothing here is a real key.
package releasetest

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"aead.dev/minisign"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/release"
)

// Key is a throwaway minisign key pair.
type Key struct {
	Public  minisign.PublicKey
	private minisign.PrivateKey
}

// NewKey makes a key pair.
func NewKey(t testing.TB) Key {
	t.Helper()
	pub, priv, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Key{Public: pub, private: priv}
}

// Line is the public key's minisign key line.
func (k Key) Line() string { return k.Public.String() }

// File is the public key as a minisign.pub file.
func (k Key) File() string {
	b, _ := k.Public.MarshalText()
	return string(b) + "\n"
}

// Sign is a minisign signature over msg.
func (k Key) Sign(msg []byte) []byte { return minisign.Sign(k.private, msg) }

// List is keys.json with version and the signing keys, signed by root.
func List(t testing.TB, root Key, version int, keys ...Key) releasetrust.SignedList {
	t.Helper()
	lines := make([]string, len(keys))
	for i, k := range keys {
		lines[i] = k.Line()
	}
	body, err := json.MarshalIndent(map[string]any{"version": version, "signing_keys": lines}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return releasetrust.SignedList{Body: body, Sig: root.Sign(body)}
}

// Trust is the trust a build with root and the floor list compiled in has.
func Trust(t testing.TB, root Key, floor releasetrust.SignedList) releasetrust.Trust {
	t.Helper()
	tr := releasetrust.NewTrust(root.File(), floor)
	if err := tr.Err(); err != nil {
		t.Fatal(err)
	}
	return tr
}

// Release is a release on a fake release repo: its tag, its flags and its
// assets by name.
type Release struct {
	Tag        string
	Draft      bool
	Prerelease bool
	Assets     map[string][]byte
}

// SignedRelease is release version with the given assets plus, when compat
// is not nil, its compat.json, and a checksums file over all of them
// signed by signer, as the release workflow publishes it.
func SignedRelease(t testing.TB, version string, signer Key, compat *releasetrust.Compat, assets map[string][]byte) *Release {
	t.Helper()
	r := &Release{Tag: "v" + version, Assets: map[string][]byte{}}
	for name, body := range assets {
		r.Assets[name] = body
	}
	if compat != nil {
		body, err := json.Marshal(compat)
		if err != nil {
			t.Fatal(err)
		}
		r.Assets[releasetrust.CompatAsset(version)] = body
	}
	names := make([]string, 0, len(r.Assets))
	for name := range r.Assets {
		names = append(names, name)
	}
	sort.Strings(names)
	var sums strings.Builder
	for _, name := range names {
		sum := sha256.Sum256(r.Assets[name])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	checksums := releasetrust.ChecksumsAsset(version)
	r.Assets[checksums] = []byte(sums.String())
	r.Assets[checksums+".minisig"] = signer.Sign([]byte(sums.String()))
	return r
}

// AttachList attaches a signed key list to the release, as every release
// carries the list current when it was cut.
func (r *Release) AttachList(l releasetrust.SignedList) *Release {
	r.Assets[release.KeyListAsset] = l.Body
	r.Assets[release.KeyListSigAsset] = l.Sig
	return r
}

// Repo is a fake release repo: GitHub's release list and the asset
// downloads, on one test server.
type Repo struct {
	mu       sync.Mutex
	releases []*Release
	srv      *httptest.Server
}

// NewRepo starts a fake release repo serving releases, listed in the
// order given.
func NewRepo(t testing.TB, releases ...*Release) *Repo {
	t.Helper()
	r := &Repo{releases: releases}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

// Add lists another release.
func (r *Repo) Add(rel *Release) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releases = append(r.releases, rel)
}

// Source reads the fake repo.
func (r *Repo) Source() releasetrust.Source {
	return releasetrust.Source{Repo: releasetrust.DefaultRepo, API: r.srv.URL, Download: r.srv.URL, Client: r.srv.Client()}
}

func (r *Repo) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.URL.Path == "/repos/"+releasetrust.DefaultRepo+"/releases" {
		type entry struct {
			Tag        string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		list := []entry{}
		for _, rel := range r.releases {
			list = append(list, entry{rel.Tag, rel.Draft, rel.Prerelease})
		}
		_ = json.NewEncoder(w).Encode(list)
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/"+releasetrust.DefaultRepo+"/releases/download/")
	if tag, name, found := strings.Cut(rest, "/"); ok && found {
		for _, rel := range r.releases {
			if body, has := rel.Assets[name]; rel.Tag == tag && has {
				_, _ = w.Write(body)
				return
			}
		}
	}
	http.NotFound(w, req)
}
