package config

import (
	"os"
	"strings"
	"testing"
)

func TestResolveSigningKeyPassesThroughPathOrID(t *testing.T) {
	for _, in := range []string{
		"",
		"/etc/gitstack/id_ed25519",
		"ABCDEF0123456789",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI bot@gitstack",
	} {
		got, err := resolveSigningKey(in)
		if err != nil {
			t.Fatalf("resolveSigningKey(%q): %v", in, err)
		}
		if got != in {
			t.Errorf("resolveSigningKey(%q) = %q; want it unchanged", in, got)
		}
	}
}

func TestResolveSigningKeyMaterializesRawMaterialToPrivateFile(t *testing.T) {
	raw := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAA\n-----END OPENSSH PRIVATE KEY-----"

	path, err := resolveSigningKey(raw)
	if err != nil {
		t.Fatalf("resolveSigningKey: %v", err)
	}
	if path == raw || !strings.HasPrefix(path, os.TempDir()) && !strings.Contains(path, "gitstack-signing") {
		t.Fatalf("expected a temp file path, got %q", path)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key file perm = %04o; want 0600 (ssh-keygen refuses looser perms)", perm)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(body), "-----BEGIN OPENSSH PRIVATE KEY-----") {
		t.Errorf("file content = %q; want the raw key material", string(body))
	}
	if !strings.HasSuffix(string(body), "\n") {
		t.Error("key file must end with a trailing newline")
	}
}

func TestResolveSigningKeyRepairsEscapedNewlines(t *testing.T) {
	// An env-var UI can flatten a multi-line key onto one line with the
	// newlines escaped as the literal two characters "\n". ssh-keygen and
	// pem.Decode both need real newlines, so resolveSigningKey must repair it.
	escaped := `-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU\nAAAA\n-----END OPENSSH PRIVATE KEY-----`

	path, err := resolveSigningKey(escaped)
	if err != nil {
		t.Fatalf("resolveSigningKey: %v", err)
	}
	if path == escaped {
		t.Fatal("expected a temp file path, got the input unchanged")
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `\n`) {
		t.Errorf("file still contains literal \\n escapes: %q", string(body))
	}
	want := "-----BEGIN OPENSSH PRIVATE KEY-----\n" +
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmU\n" +
		"AAAA\n" +
		"-----END OPENSSH PRIVATE KEY-----\n"
	if string(body) != want {
		t.Errorf("file content = %q; want %q", string(body), want)
	}
}

func TestResolveSigningKeyCollapsesRealCRLF(t *testing.T) {
	// A key pasted from a Windows clipboard can arrive with real CRLF endings;
	// collapse them to LF so the private key parses cleanly.
	crlf := "-----BEGIN OPENSSH PRIVATE KEY-----\r\nb3BlbnNzaC1rZXktdjEAAAA\r\n-----END OPENSSH PRIVATE KEY-----\r\n"

	path, err := resolveSigningKey(crlf)
	if err != nil {
		t.Fatalf("resolveSigningKey: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "\r") {
		t.Errorf("file still contains carriage returns: %q", string(body))
	}
}
