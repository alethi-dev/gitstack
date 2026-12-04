package config

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// repoWithOrigin is a repository whose origin is url, with a committed-style
// .gitstack/policy.toml; gitstack also gives it gs's local manifest, the
// mark of a repository gs has worked in.
func repoWithOrigin(t *testing.T, url string, gitstack bool) string {
	t.Helper()
	repo := initGitRepo(t)
	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", url).CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}
	if err := os.Mkdir(filepath.Join(repo, ".gitstack"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitstack", "policy.toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if gitstack {
		if err := os.WriteFile(filepath.Join(repo, ".gitstack", "branch-reviews.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

func TestRemoteMatchPicksTheProfileForTheOrigin(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "https://gitstack.sh")
	writeProfile(t, home, "work", "https://git.example.com")

	t.Chdir(repoWithOrigin(t, "https://git.example.com/acme/site.git", true))
	_, p, err := LoadResolved()
	if err != nil || p.Name != "work" || p.Source != SourceRemote {
		t.Fatalf("resolved %+v, %v; want work from the remote", p, err)
	}

	// The default serving the origin stays the default.
	t.Chdir(repoWithOrigin(t, "https://gitstack.sh/joel/site.git", true))
	if _, p, err := LoadResolved(); err != nil || p.Name != DefaultProfileName || p.Source != SourceDefault {
		t.Errorf("resolved %+v, %v; want the default", p, err)
	}

	// An explicit selector still wins over the remote.
	t.Chdir(repoWithOrigin(t, "https://git.example.com/acme/site.git", true))
	t.Setenv(ProfileEnv, DefaultProfileName)
	if _, p, err := LoadResolved(); err != nil || p.Name != DefaultProfileName || p.Source != SourceEnv {
		t.Errorf("resolved %+v, %v; want GS_PROFILE's", p, err)
	}
}

func TestRemoteMatchRefusesNoneOrSeveral(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "https://gitstack.sh")

	// A GitStack repository on a server no profile signs in to.
	t.Chdir(repoWithOrigin(t, "https://git.example.com/acme/site.git", true))
	_, _, err := LoadResolved()
	var mm *remoteMismatchError
	if !errors.As(err, &mm) || mm.ErrorCode() != "no_profile_for_remote" {
		t.Fatalf("err = %v; want no_profile_for_remote", err)
	}

	// A clone from a GitHub mirror, which has the repo's committed
	// .gitstack/policy.toml but no gs state, is left alone.
	t.Chdir(repoWithOrigin(t, "https://github.com/acme/site.git", false))
	if _, p, err := LoadResolved(); err != nil || p.Name != DefaultProfileName {
		t.Errorf("resolved %+v, %v; want the default for a foreign repo", p, err)
	}

	// Two profiles on the origin's server: the repo has to pick.
	writeProfile(t, home, "dev", "https://127.0.0.1:21953")
	writeProfile(t, home, "dev2", "https://127.0.0.1:21953")
	t.Chdir(repoWithOrigin(t, "https://127.0.0.1:21953/dev/sandbox.git", true))
	if _, _, err := LoadResolved(); !errors.As(err, &mm) || mm.ErrorCode() != "ambiguous_profile" {
		t.Errorf("err = %v; want ambiguous_profile", err)
	}

	// gs login, which may be making the missing profile, is not refused.
	if _, err := ResolveProfileTarget(repoWithOrigin(t, "https://git.example.com/acme/x.git", true)); err != nil {
		t.Errorf("ResolveProfileTarget = %v; want the default to log in to", err)
	}
}

func TestPinCloneAndPinToServer(t *testing.T) {
	home := setupProfileTest(t)
	writeProfile(t, home, DefaultProfileName, "https://gitstack.sh")
	writeProfile(t, home, "work", "https://git.example.com")

	repo := repoWithOrigin(t, "https://git.example.com/acme/site.git", false)
	name, pinned, err := PinClone(repo)
	if err != nil || !pinned || name != "work" {
		t.Fatalf("PinClone = %q, %v, %v; want work pinned", name, pinned, err)
	}
	if pin, _ := ReadRepoPin(repo); pin != "work" {
		t.Errorf("pin = %q; want work", pin)
	}

	// A clone from a server no profile signs in to stays unpinned.
	foreign := repoWithOrigin(t, "https://github.com/acme/site.git", false)
	if _, pinned, err := PinClone(foreign); err != nil || pinned {
		t.Errorf("PinClone(foreign) pinned %v, %v; want unpinned", pinned, err)
	}
	// gs login pins only a repo of the server it signed in to.
	if pinned, _ := PinToServer(foreign, "work"); pinned {
		t.Error("PinToServer pinned a repo of another server")
	}
}

func TestServerOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://git.example.com/acme/site.git":      "https://git.example.com",
		"https://GIT.example.com:8443/acme/site.git": "https://git.example.com:8443",
		"git@github.com:acme/site.git":               "",
		"/srv/repos/site.git":                        "",
	} {
		if got := ServerOf(in); got != want {
			t.Errorf("ServerOf(%q) = %q; want %q", in, got, want)
		}
	}
}
