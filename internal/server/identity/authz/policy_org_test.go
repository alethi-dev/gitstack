package authz

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func orgRepo(installID int64, vis registry.Visibility) *registry.Repo {
	return &registry.Repo{
		ID:        repotest.ID("alethi-dev", "gitstack"),
		Namespace: "alethi-dev", Name: "gitstack", OwnerULID: "importer",
		Visibility: vis,
		GitHubLink: registry.GitHubLink{InstallationID: installID},
	}
}

func TestOrgMember_ReadWriteNotAdmin_PrivateRepo(t *testing.T) {
	r := orgRepo(42, registry.VisibilityPrivate)
	member := &users.User{ULID: "u1", OrgMemberships: map[string]string{"alethi-dev": registry.OrgRoleMember}}

	if !CanRead(member, r) {
		t.Error("org member should read a private org repo")
	}
	if !CanWrite(member, r) {
		t.Error("org member should write a private org repo")
	}
	if CanAdmin(member, r) {
		t.Error("org member must NOT have admin (delete/visibility/collabs)")
	}
}

// Stored org membership is the primary grant: any role reads and writes the
// org's repos (matched by namespace, no installation needed), and only
// owner/admin roles reach CanAdmin.
func TestOrgMembership_RoleSemantics(t *testing.T) {
	r := orgRepo(42, registry.VisibilityPrivate)
	cases := []struct {
		name               string
		memberships        map[string]string
		read, write, admin bool
	}{
		{"member", map[string]string{"alethi-dev": registry.OrgRoleMember}, true, true, false},
		{"admin", map[string]string{"alethi-dev": registry.OrgRoleAdmin}, true, true, true},
		{"owner", map[string]string{"alethi-dev": registry.OrgRoleOwner}, true, true, true},
		{"other-org-only", map[string]string{"beta": registry.OrgRoleOwner}, false, false, false},
		{"no-memberships", nil, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &users.User{ULID: "u1", OrgMemberships: c.memberships}
			if got := CanRead(u, r); got != c.read {
				t.Errorf("CanRead = %v; want %v", got, c.read)
			}
			if got := CanWrite(u, r); got != c.write {
				t.Errorf("CanWrite = %v; want %v", got, c.write)
			}
			if got := CanAdmin(u, r); got != c.admin {
				t.Errorf("CanAdmin = %v; want %v", got, c.admin)
			}
		})
	}
}

// The transitional installation fallback is gone: a shared GitHub App
// installation id alone grants NOTHING. Org access flows only through a
// stored membership row (loaded onto OrgMemberships at auth).
func TestInstallationOnly_NoAccess(t *testing.T) {
	r := orgRepo(42, registry.VisibilityPrivate)
	unsynced := &users.User{ULID: "u3", GitHubInstallations: []int64{42}}

	if CanRead(unsynced, r) {
		t.Error("a matching installation id must no longer grant read")
	}
	if CanWrite(unsynced, r) {
		t.Error("a matching installation id must no longer grant write")
	}
	if CanAdmin(unsynced, r) {
		t.Error("a matching installation id must never grant admin")
	}
}

func TestNonMember_DeniedPrivateOrgRepo(t *testing.T) {
	r := orgRepo(42, registry.VisibilityPrivate)
	outsider := &users.User{ULID: "u2", GitHubInstallations: []int64{99}}

	if CanRead(outsider, r) {
		t.Error("user without org membership must not read a private org repo")
	}
	if CanWrite(outsider, r) {
		t.Error("user without org membership must not write a private org repo")
	}
}

func TestImporter_KeepsAdmin(t *testing.T) {
	r := orgRepo(42, registry.VisibilityPrivate)
	importer := &users.User{ULID: "importer", GitHubInstallations: nil}
	if !CanAdmin(importer, r) {
		t.Error("the importer (OwnerULID) keeps admin on the org repo")
	}
}

func TestPersonalNamespace_NoOrgWidening(t *testing.T) {
	r := &registry.Repo{ID: repotest.ID("alice", "x"), Namespace: "alice", Name: "x", OwnerULID: "alice", Visibility: registry.VisibilityPrivate}
	other := &users.User{ULID: "bob", OrgMemberships: map[string]string{"acme": registry.OrgRoleOwner}}
	if CanRead(other, r) {
		t.Error("org memberships must never grant access to a personal namespace")
	}
}
