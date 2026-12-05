//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGoInstallFromPublicRepo installs a command from a public repo with
// the real go command, as a user on GOPROXY=direct does:
//
//	go install <host>/alice/<repo>/cmd/hello@latest
//
// The go command looks the import path up with ?go-get=1, reads the tags
// over an anonymous git ls-remote, and fetches the tagged commit. An
// import path cannot carry a port, so the test names the server
// gitstack.test and sends the go command's and git's requests to it as an
// HTTP proxy; GOINSECURE lets both use plain http.
func TestGoInstallFromPublicRepo(t *testing.T) {
	t.Parallel()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command on PATH")
	}
	n := repoCounter.Add(1)
	name := fmt.Sprintf("gomod%d", n)
	if out, err := runGS("", "repo", "create", "--visibility", "public", name); err != nil {
		t.Fatalf("gs repo create: %v\n%s", err, out)
	}
	module := "gitstack.test/alice/" + name
	seedMainWithFiles(t, name, map[string]string{
		"go.mod":            "module " + module + "\n\ngo 1.21\n",
		"cmd/hello/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hello from " + name + "\") }\n",
	})
	clone := t.TempDir()
	mustGitIn(t, clone, "clone", "-q", serverURL+"/alice/"+name+".git", ".")
	mustGitIn(t, clone, "tag", "v0.1.0", "origin/main")
	mustGitIn(t, clone, "push", "-q", "origin", "refs/tags/v0.1.0")

	tmp := t.TempDir()
	gobin := filepath.Join(tmp, "bin")
	cmd := exec.Command(goBin, "install", module+"/cmd/hello@latest")
	cmd.Dir = tmp
	cmd.Env = append(withoutEnv(os.Environ(), "GOFLAGS", "GOPROXY", "GOPRIVATE", "GONOSUMDB", "GONOPROXY", "NO_PROXY", "no_proxy"),
		"GOPROXY=direct",
		"GOSUMDB=off",
		"GOINSECURE=gitstack.test",
		"GOTOOLCHAIN=local",
		"GO111MODULE=on",
		"GOFLAGS=-modcacherw",
		"GOPATH="+filepath.Join(tmp, "gopath"),
		"GOMODCACHE="+filepath.Join(tmp, "modcache"),
		"GOBIN="+gobin,
		"HTTP_PROXY="+serverURL,
		"HTTPS_PROXY="+serverURL,
		"http_proxy="+serverURL,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go install %s/cmd/hello@latest: %v\n%s", module, err, out)
	}
	out, err := exec.Command(filepath.Join(gobin, "hello")).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "hello from "+name {
		t.Fatalf("installed hello: %v\n%s", err, out)
	}
}

// withoutEnv is env with the named variables taken out.
func withoutEnv(env []string, names ...string) []string {
	out := env[:0:0]
	for _, kv := range env {
		keep := true
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, kv)
		}
	}
	return out
}
