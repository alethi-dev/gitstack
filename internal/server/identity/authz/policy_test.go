package authz

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestPolicy(t *testing.T) {
	owner := &users.User{ULID: "01OWNER", Handle: "alice"}
	admin := &users.User{ULID: "01ADMIN", Handle: "root", IsAdmin: true}
	writer := &users.User{ULID: "01WRITER", Handle: "bob"}
	reader := &users.User{ULID: "01READER", Handle: "carol"}
	repoOwner := &users.User{ULID: "01REPOOWNER", Handle: "dana"}
	stranger := &users.User{ULID: "01STRANGE", Handle: "eve"}

	repo := &registry.Repo{
		ID:        repotest.ID("alice", "site"),
		Namespace: "alice", Name: "site", OwnerULID: "01OWNER",
		OwnerCollabs: []string{"01REPOOWNER"},
		WriteCollabs: []string{"01WRITER"},
		ReadCollabs:  []string{"01READER"},
	}

	cases := []struct {
		name               string
		user               *users.User
		read, write, admin bool
	}{
		{"nil", nil, false, false, false},
		{"owner", owner, true, true, true},
		{"admin", admin, true, true, true},
		{"repo-owner", repoOwner, true, true, true},
		{"writer", writer, true, true, false},
		{"reader", reader, true, false, false},
		{"stranger", stranger, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := CanRead(c.user, repo); got != c.read {
				t.Errorf("CanRead = %v; want %v", got, c.read)
			}
			if got := CanWrite(c.user, repo); got != c.write {
				t.Errorf("CanWrite = %v; want %v", got, c.write)
			}
			if got := CanAdmin(c.user, repo); got != c.admin {
				t.Errorf("CanAdmin = %v; want %v", got, c.admin)
			}
		})
	}
}

func TestAllows(t *testing.T) {
	u := &users.User{ULID: "01U"}
	r := &registry.Repo{OwnerULID: "01U"}
	for _, p := range []Perm{PermRead, PermWrite, PermAdmin} {
		if !Allows(p, u, r) {
			t.Errorf("Allows(%d) = false; want true", p)
		}
	}
	if Allows(Perm(99), u, r) {
		t.Errorf("Allows(invalid perm) = true")
	}
}

func TestPolicyNilRepo(t *testing.T) {
	u := &users.User{IsAdmin: true}
	if CanRead(u, nil) || CanWrite(u, nil) || CanAdmin(u, nil) {
		t.Errorf("admin gets perms on nil repo")
	}
}

func TestPolicyPublicVisibility(t *testing.T) {
	owner := &users.User{ULID: "01OWNER", Handle: "alice"}
	stranger := &users.User{ULID: "01STRANGE", Handle: "eve"}

	publicRepo := &registry.Repo{
		ID:         repotest.ID("alice", "site"),
		Namespace:  "alice",
		Name:       "site",
		OwnerULID:  "01OWNER",
		Visibility: registry.VisibilityPublic,
	}

	cases := []struct {
		name               string
		user               *users.User
		read, write, admin bool
	}{
		{"anon_public_read", nil, true, false, false},
		{"stranger_public_read", stranger, true, false, false},
		{"owner_public_admin", owner, true, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := CanRead(c.user, publicRepo); got != c.read {
				t.Errorf("CanRead = %v; want %v", got, c.read)
			}
			if got := CanWrite(c.user, publicRepo); got != c.write {
				t.Errorf("CanWrite = %v; want %v", got, c.write)
			}
			if got := CanAdmin(c.user, publicRepo); got != c.admin {
				t.Errorf("CanAdmin = %v; want %v", got, c.admin)
			}
		})
	}
}

// PermLanePush is a signed-in user's push into their own lane: any user on
// a public repo, nobody on a private one (where writers push branches).
// Which refs it covers is pre-receive's question (gitcallbacks).
func TestPolicyLanePush(t *testing.T) {
	owner := &users.User{ULID: "01OWNER", Handle: "alice"}
	writer := &users.User{ULID: "01WRITER", Handle: "bob"}
	stranger := &users.User{ULID: "01STRANGE", Handle: "eve"}
	public := &registry.Repo{Namespace: "alice", Name: "site", OwnerULID: "01OWNER",
		WriteCollabs: []string{"01WRITER"}, Visibility: registry.VisibilityPublic}
	private := &registry.Repo{Namespace: "alice", Name: "site", OwnerULID: "01OWNER",
		WriteCollabs: []string{"01WRITER"}, Visibility: registry.VisibilityPrivate}

	cases := []struct {
		name     string
		user     *users.User
		repo     *registry.Repo
		lane     bool
		transprt bool // Allows(PermLanePush): who reaches receive-pack
	}{
		{"anonymous, public", nil, public, false, false},
		{"stranger, public", stranger, public, true, true},
		{"stranger, private", stranger, private, false, false},
		{"writer, public", writer, public, true, true},
		{"writer, private", writer, private, false, true},
		{"owner, private", owner, private, false, true},
		{"stranger, nil repo", stranger, nil, false, false},
	}
	for _, c := range cases {
		if got := CanLanePush(c.user, c.repo); got != c.lane {
			t.Errorf("%s: CanLanePush = %v; want %v", c.name, got, c.lane)
		}
		if got := Allows(PermLanePush, c.user, c.repo); got != c.transprt {
			t.Errorf("%s: Allows(PermLanePush) = %v; want %v", c.name, got, c.transprt)
		}
	}
}
