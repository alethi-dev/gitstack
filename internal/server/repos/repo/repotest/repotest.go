// Package repotest places test repos the way the server does, by stable
// id, with the id derived from the repo's name so a fixture and the
// registry row a test writes for it agree without passing the id around.
// The server itself always mints a fresh id (registry.NewID): only tests
// derive one.
package repotest

import (
	"crypto/sha256"

	okulid "github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// ID is the stable id tests give the repo ns/name: a ULID made from a hash
// of the name, the same on every call.
func ID(ns, name string) string {
	sum := sha256.Sum256([]byte(ns + "/" + name))
	var u okulid.ULID
	copy(u[:], sum[:16])
	return u.String()
}

// RepoID names the test repo ns/name to the git side.
func RepoID(ns, name string) gitserver.RepoID {
	return gitserver.RepoIDFor(ID(ns, name), ns, name)
}

// Path is where the test repo ns/name lives under root.
func Path(root, ns, name string) string {
	p, err := gsrepo.Dir(root, ID(ns, name))
	if err != nil {
		panic(err)
	}
	return p
}

// Dir is where the repo with stable id lives under root, for a test that
// reads the id back from a registry row the server wrote.
func Dir(root, id string) string {
	p, err := gsrepo.Dir(root, id)
	if err != nil {
		panic(err)
	}
	return p
}

// Create makes the test repo ns/name under root: an empty bare repo, as
// gsrepo.Create makes one.
func Create(root, ns, name string) error {
	return gsrepo.Create(root, ID(ns, name))
}

// CreateWithOptions is Create with gsrepo's options.
func CreateWithOptions(root, ns, name string, opts gsrepo.CreateOptions) error {
	return gsrepo.CreateWithOptions(root, ID(ns, name), opts)
}
