package gitcmd

import (
	"reflect"
	"testing"
)

func TestWithSigningConfigSSH(t *testing.T) {
	got := WithSigningConfig([]string{"--git-dir", "/repo.git"}, Signing{
		Enabled: true,
		Key:     "/keys/bot.pub",
		Format:  "ssh",
		Program: "/usr/bin/ssh-keygen",
	})
	want := []string{
		"--git-dir", "/repo.git",
		"-c", "gpg.format=ssh",
		"-c", "user.signingkey=/keys/bot.pub",
		"-c", "gpg.ssh.program=/usr/bin/ssh-keygen",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("WithSigningConfig = %#v; want %#v", got, want)
	}
}

func TestNormalizeSigningFormat(t *testing.T) {
	got, err := NormalizeSigningFormat("SSH")
	if err != nil {
		t.Fatalf("NormalizeSigningFormat: %v", err)
	}
	if got != "ssh" {
		t.Fatalf("NormalizeSigningFormat = %q; want ssh", got)
	}
	if _, err := NormalizeSigningFormat("minisign"); err == nil {
		t.Fatal("NormalizeSigningFormat accepted unsupported format")
	}
}
