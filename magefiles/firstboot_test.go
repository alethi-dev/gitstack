//go:build mage

package main

import (
	"strings"
	"testing"
)

func TestFirstBootSandboxIsAFreshSelfHost(t *testing.T) {
	root := "/work/gitstack"
	t.Setenv("GITSTACK_FIRSTBOOT_PORT", "")
	t.Setenv(sandboxPortEnv, "")
	fb, err := firstBootPort(root)
	if err != nil {
		t.Fatal(err)
	}
	sb, _ := sandboxPort(root)
	if fb == sb {
		t.Errorf("first-boot port %d is the sandbox's", fb)
	}

	p := firstBootProfile(root)
	p.Port, p.Scheme = fb, "https"
	if !strings.HasPrefix(p.BaseURL(), "https://localhost:") {
		t.Errorf("BaseURL = %s; passkeys need localhost", p.BaseURL())
	}
	env := renderFirstBootEnv(p, "k")
	for _, want := range []string{"GITSTACK_HOSTED=false\n", "GITSTACK_DATABASE_URL=", "GITSTACK_TLS_CERT_FILE=",
		`GITSTACK_OBJSTORE="file:///work/gitstack/dev/firstboot/server/storage-objects"`, "GITSTACK_STORAGE_SCRATCH="} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	// The wizard sets these; env would decide over it and hide its controls.
	for _, unwanted := range []string{"GITSTACK_SIGNUP_MODE", "GITSTACK_GH_APP_MODE", "GITSTACK_GH_APP_ID"} {
		if strings.Contains(env, unwanted) {
			t.Errorf("env sets %s, which the wizard should set:\n%s", unwanted, env)
		}
	}
}

func TestSetupTokenLine(t *testing.T) {
	line := `{"time":"x","level":"WARN","msg":"This server has no users yet. Open https://localhost:1/setup and enter this setup token: aaaabbbbccccddddeeeeffffgggghhhh"}`
	m := setupTokenLine.FindStringSubmatch(line)
	if m == nil || m[1] != "aaaabbbbccccddddeeeeffffgggghhhh" {
		t.Errorf("token = %v", m)
	}
}
