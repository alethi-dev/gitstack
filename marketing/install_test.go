//go:build !windows

package marketing

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"aead.dev/minisign"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
)

// The install.sh tests run public/install.sh against a release served from a
// folder (GITSTACK_INSTALL_BASE_URL with a file:// URL), with a PATH that
// holds only the tools the script needs, so each test picks which signature
// verifier the script finds: minisign, OpenSSL 3, or none.

const installTag = "v9.9.9"

// fakeGS is the "binary" in the test release.
const fakeGS = "#!/bin/sh\necho fake gs\n"

var signingKeysLine = regexp.MustCompile(`(?m)^SIGNING_KEYS="([^"]*)"$`)

// The script trusts the signing keys of the key list compiled into gs, so a
// key rotation that updates release/keys.json must update install.sh too.
func TestInstallScript_KeysMatchKeyList(t *testing.T) {
	trust := releasetrust.Compiled()
	if err := trust.Err(); err != nil {
		t.Fatalf("compiled release trust: %v", err)
	}
	m := signingKeysLine.FindSubmatch(installScript(t))
	if m == nil {
		t.Fatal(`install.sh has no SIGNING_KEYS="..." line`)
	}
	got := strings.Fields(string(m[1]))
	want := trust.Floor().Keys()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("install.sh SIGNING_KEYS = %q, want release/keys.json's signing keys %q", got, want)
	}
}

func TestInstallScript_VerifiesSignature(t *testing.T) {
	key := newInstallKey(t)
	for _, verifier := range availableVerifiers(t) {
		for name, sign := range map[string]func([]byte) []byte{
			"prehashed": key.signHashed,
			"legacy":    key.signLegacy,
		} {
			t.Run(verifier+"/"+name, func(t *testing.T) {
				rel := newRelease(t, sign)
				out, err := rel.run(t, scriptTrusting(t, key.line()), tools(t, verifier))
				if err != nil {
					t.Fatalf("install failed: %v\n%s", err, out)
				}
				if !strings.Contains(out, "Checking the release signature") || !strings.Contains(out, "Signature OK") || strings.Contains(out, "checksum only") {
					t.Errorf("output does not say the signature was checked:\n%s", out)
				}
				rel.assertInstalled(t)
			})
		}
	}
}

// A signature the minisign tool made, checked by the OpenSSL path: the
// format the release's sign job writes.
func TestInstallScript_OpenSSLVerifiesMinisignCLI(t *testing.T) {
	if !hasVerifier(t, "openssl") || !hasVerifier(t, "minisign") {
		t.Skip("needs both minisign and OpenSSL 3")
	}
	dir := t.TempDir()
	pub, sec := filepath.Join(dir, "k.pub"), filepath.Join(dir, "k.key")
	gen := append(ed25519KeyArgs(t), "-W", "-p", pub, "-s", sec)
	if out, err := exec.Command("minisign", gen...).CombinedOutput(); err != nil {
		t.Fatalf("minisign -G: %v\n%s", err, out)
	}
	pubFile, err := os.ReadFile(pub)
	if err != nil {
		t.Fatal(err)
	}
	keyLine := strings.TrimSpace(strings.Split(string(pubFile), "\n")[1])
	rel := newRelease(t, func(msg []byte) []byte {
		f := filepath.Join(dir, "sums.txt")
		if err := os.WriteFile(f, msg, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("minisign", "-S", "-s", sec, "-m", f, "-t", "gitstack test release").CombinedOutput(); err != nil {
			t.Fatalf("minisign -S: %v\n%s", err, out)
		}
		sig, err := os.ReadFile(f + ".minisig")
		if err != nil {
			t.Fatal(err)
		}
		return sig
	})
	if out, err := rel.run(t, scriptTrusting(t, keyLine), tools(t, "openssl")); err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	rel.assertInstalled(t)
}

func TestInstallScript_RefusesBadSignature(t *testing.T) {
	key, other := newInstallKey(t), newInstallKey(t)
	cases := map[string]func(rel *release){
		"checksums changed after signing": func(rel *release) {
			rel.write(t, rel.checksumsName(), append(rel.read(t, rel.checksumsName()), "0000  extra\n"...))
		},
		"signed by another key": func(rel *release) {
			rel.write(t, rel.checksumsName()+".minisig", other.signHashed(rel.read(t, rel.checksumsName())))
		},
		"no signature": func(rel *release) {
			if err := os.Remove(rel.path(rel.checksumsName() + ".minisig")); err != nil {
				t.Fatal(err)
			}
		},
		"trusted comment changed": func(rel *release) {
			sig := rel.read(t, rel.checksumsName()+".minisig")
			rel.write(t, rel.checksumsName()+".minisig", bytes.Replace(sig, []byte("\ntrusted comment: "), []byte("\ntrusted comment: x"), 1))
		},
	}
	for _, verifier := range availableVerifiers(t) {
		for name, tamper := range cases {
			t.Run(verifier+"/"+name, func(t *testing.T) {
				rel := newRelease(t, key.signHashed)
				tamper(rel)
				out, err := rel.run(t, scriptTrusting(t, key.line()), tools(t, verifier))
				if err == nil {
					t.Fatalf("install succeeded, want a refusal:\n%s", out)
				}
				if !strings.Contains(out, "refusing") {
					t.Errorf("output does not refuse:\n%s", out)
				}
				rel.assertNotInstalled(t)
			})
		}
	}
}

func TestInstallScript_NoVerifier(t *testing.T) {
	key := newInstallKey(t)
	t.Run("checksum only, and says so", func(t *testing.T) {
		rel := newRelease(t, key.signHashed)
		out, err := rel.run(t, scriptTrusting(t, key.line()), tools(t, ""))
		if err != nil {
			t.Fatalf("install failed: %v\n%s", err, out)
		}
		for _, want := range []string{"checked the SHA-256 checksum only", "install minisign and run this again", "GITSTACK_INSTALL_REQUIRE_SIGNATURE=1"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
		rel.assertInstalled(t)
	})
	t.Run("required signature refuses", func(t *testing.T) {
		rel := newRelease(t, key.signHashed)
		out, err := rel.run(t, scriptTrusting(t, key.line()), tools(t, ""), "GITSTACK_INSTALL_REQUIRE_SIGNATURE=1")
		if err == nil || !strings.Contains(out, "GITSTACK_INSTALL_REQUIRE_SIGNATURE is set") {
			t.Fatalf("err = %v, want a refusal naming GITSTACK_INSTALL_REQUIRE_SIGNATURE:\n%s", err, out)
		}
		rel.assertNotInstalled(t)
	})
	// macOS's openssl is LibreSSL, with no Ed25519 or BLAKE2b: the script
	// must treat it as no verifier rather than refuse every release.
	if out, err := exec.Command("/usr/bin/openssl", "version").Output(); err == nil && strings.HasPrefix(string(out), "LibreSSL") {
		t.Run("LibreSSL is no verifier", func(t *testing.T) {
			rel := newRelease(t, key.signHashed)
			bin := tools(t, "")
			if err := os.Symlink("/usr/bin/openssl", filepath.Join(bin, "openssl")); err != nil {
				t.Fatal(err)
			}
			out, err := rel.run(t, scriptTrusting(t, key.line()), bin)
			if err != nil || !strings.Contains(out, "checked the SHA-256 checksum only") {
				t.Fatalf("err = %v, want a checksum-only install:\n%s", err, out)
			}
			rel.assertInstalled(t)
		})
	}
}

func TestInstallScript_RefusesChecksumMismatch(t *testing.T) {
	key := newInstallKey(t)
	for _, verifier := range append(availableVerifiers(t), "") {
		t.Run("verifier="+verifier, func(t *testing.T) {
			rel := newRelease(t, key.signHashed)
			rel.write(t, rel.archiveName(), tarGz(t, "#!/bin/sh\necho evil\n"))
			out, err := rel.run(t, scriptTrusting(t, key.line()), tools(t, verifier))
			if err == nil || !strings.Contains(out, "checksum mismatch") {
				t.Fatalf("err = %v, want a checksum mismatch:\n%s", err, out)
			}
			rel.assertNotInstalled(t)
		})
	}
}

// A curl | sh download cut off anywhere before the last line runs nothing:
// the script is one function called on the last line.
func TestInstallScript_TruncatedRunsNothing(t *testing.T) {
	key := newInstallKey(t)
	script := []byte(strings.Replace(string(installScript(t)), signingKeysLine.FindString(string(installScript(t))), `SIGNING_KEYS="`+key.line()+`"`, 1))
	lastLine := bytes.LastIndexByte(bytes.TrimRight(script, "\n"), '\n') + 1
	if got := strings.TrimSpace(string(script[lastLine:])); got != `main "$@"` {
		t.Fatalf(`install.sh's last line = %q, want main "$@"`, got)
	}

	rel := newRelease(t, key.signHashed)
	bin := tools(t, "")
	// curl logs each call, so a prefix that downloads anything shows.
	calls := filepath.Join(t.TempDir(), "curl-calls")
	realCurl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("needs curl")
	}
	if err := os.Remove(filepath.Join(bin, "curl")); err != nil {
		t.Fatal(err)
	}
	shim := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> %q\nexec %q \"$@\"\n", calls, realCurl)
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}

	// Every line boundary and every line's midpoint before the last line.
	var cuts []int
	for i := 0; i < lastLine; {
		end := i + bytes.IndexByte(script[i:], '\n') + 1
		cuts = append(cuts, i, i+(end-i)/2)
		i = end
	}
	cuts = append(cuts, lastLine)
	dir := t.TempDir()
	for _, n := range cuts {
		path := filepath.Join(dir, "install.sh")
		if err := os.WriteFile(path, script[:n], 0o600); err != nil {
			t.Fatal(err)
		}
		out, _ := rel.run(t, path, bin)
		if _, err := os.Stat(calls); err == nil {
			t.Fatalf("the script cut at byte %d (of %d) downloaded:\n%s\n%s", n, len(script), script[:n], out)
		}
		if strings.Contains(out, "Installing gs") {
			t.Fatalf("the script cut at byte %d ran:\n%s", n, out)
		}
		rel.assertNotInstalled(t)
	}

	// The whole script does download and install, so the checks above can
	// see a run.
	path := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(path, script, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := rel.run(t, path, bin); err != nil {
		t.Fatalf("the whole script failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(calls); err != nil {
		t.Fatal("the whole script never called curl")
	}
	rel.assertInstalled(t)
}

// installKey is a throwaway minisign key pair.
type installKey struct {
	pub  minisign.PublicKey
	priv minisign.PrivateKey
}

func newInstallKey(t *testing.T) installKey {
	t.Helper()
	pub, priv, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return installKey{pub: pub, priv: priv}
}

func (k installKey) line() string { return k.pub.String() }

// signHashed signs the BLAKE2b-512 hash of msg (algorithm "ED"), as the
// minisign tool does by default and the release's sign job does.
func (k installKey) signHashed(msg []byte) []byte {
	r := minisign.NewReader(bytes.NewReader(msg))
	if _, err := io.Copy(io.Discard, r); err != nil {
		panic(err)
	}
	return r.SignWithComments(k.priv, "gitstack test release", "signature from a test key")
}

// signLegacy signs msg itself (algorithm "Ed").
func (k installKey) signLegacy(msg []byte) []byte {
	return minisign.SignWithComments(k.priv, msg, "gitstack test release", "signature from a test key")
}

// release is a fake release folder, served to the script as
// GITSTACK_INSTALL_BASE_URL, and the home the script installs into.
type release struct {
	base, home string
}

func newRelease(t *testing.T, sign func([]byte) []byte) *release {
	t.Helper()
	rel := &release{base: t.TempDir(), home: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(rel.base, installTag), 0o755); err != nil {
		t.Fatal(err)
	}
	archive := tarGz(t, fakeGS)
	sum := sha256.Sum256(archive)
	checksums := []byte(hex.EncodeToString(sum[:]) + "  " + rel.archiveName() + "\n" +
		strings.Repeat("0", 64) + "  gitstack_9.9.9_compat.json\n")
	rel.write(t, rel.archiveName(), archive)
	rel.write(t, rel.checksumsName(), checksums)
	rel.write(t, rel.checksumsName()+".minisig", sign(checksums))
	return rel
}

func (r *release) archiveName() string {
	return fmt.Sprintf("gitstack_9.9.9_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
}

func (r *release) checksumsName() string { return "gitstack_9.9.9_checksums.txt" }

func (r *release) path(name string) string { return filepath.Join(r.base, installTag, name) }

func (r *release) write(t *testing.T, name string, body []byte) {
	t.Helper()
	if err := os.WriteFile(r.path(name), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r *release) read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(r.path(name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (r *release) installed() string { return filepath.Join(r.home, "bin", "gs") }

func (r *release) assertInstalled(t *testing.T) {
	t.Helper()
	b, err := os.ReadFile(r.installed())
	if err != nil || string(b) != fakeGS {
		t.Fatalf("installed gs = %q, %v; want the release's", b, err)
	}
}

func (r *release) assertNotInstalled(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(r.installed()); err == nil {
		t.Fatal("gs was installed")
	}
}

// run runs script with sh, PATH set to bin, and the release as the
// download base. It returns stdout and stderr together.
func (r *release) run(t *testing.T, script, bin string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(filepath.Join(bin, "sh"), script)
	cmd.Env = append([]string{
		"PATH=" + bin,
		"HOME=" + r.home,
		"SHELL=/bin/sh",
		"TMPDIR=" + t.TempDir(),
		"GITSTACK_VERSION=" + installTag,
		"GITSTACK_INSTALL_DIR=" + filepath.Join(r.home, "bin"),
		"GITSTACK_MODIFY_PATH=0",
		"GITSTACK_INSTALL_BASE_URL=file://" + r.base,
	}, env...)
	// No controlling terminal, so the script never prompts.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func installScript(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("public", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// scriptTrusting is install.sh with SIGNING_KEYS set to keys.
func scriptTrusting(t *testing.T, keys ...string) string {
	t.Helper()
	s := installScript(t)
	if !signingKeysLine.Match(s) {
		t.Fatal(`install.sh has no SIGNING_KEYS="..." line`)
	}
	s = signingKeysLine.ReplaceAll(s, []byte(`SIGNING_KEYS="`+strings.Join(keys, " ")+`"`))
	path := filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(path, s, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// tools is a folder of links to the commands install.sh runs, plus the
// verifier named ("minisign", "openssl", or "" for none).
func tools(t *testing.T, verifier string) string {
	t.Helper()
	bin := t.TempDir()
	link := func(name string, required bool) {
		p, err := exec.LookPath(name)
		if err != nil {
			if required {
				t.Skipf("needs %s", name)
			}
			return
		}
		if err := os.Symlink(p, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sh", "uname", "tar", "curl", "mktemp", "rm", "grep", "cut", "tr",
		"chmod", "mv", "mkdir", "dirname", "basename", "head", "sed", "od", "dd", "wc", "cat", "cp"} {
		link(name, true)
	}
	// GNU tar runs gzip for -z; shasum is the macOS fallback for sha256sum.
	for _, name := range []string{"gzip", "sha256sum", "shasum"} {
		link(name, false)
	}
	if verifier != "" {
		link(verifier, true)
	}
	return bin
}

// availableVerifiers is the verifiers the script can use on this machine.
func availableVerifiers(t *testing.T) []string {
	var out []string
	for _, v := range []string{"minisign", "openssl"} {
		if hasVerifier(t, v) {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		t.Log("neither minisign nor OpenSSL 3 is installed; the signature cases are skipped")
	}
	return out
}

// ed25519KeyArgs makes minisign generate an Ed25519 key, the kind releases
// are signed with. minisign 2 makes an SLH-DSA key unless given -E, which
// 0.x does not know.
func ed25519KeyArgs(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("minisign", "-v").CombinedOutput()
	if err != nil {
		t.Fatalf("minisign -v: %v\n%s", err, out)
	}
	if strings.HasPrefix(string(out), "minisign 0.") {
		return []string{"-G"}
	}
	return []string{"-G", "-E"}
}

func hasVerifier(t *testing.T, name string) bool {
	if _, err := exec.LookPath(name); err != nil {
		return false
	}
	if name != "openssl" {
		return true
	}
	out, err := exec.Command("openssl", "version").Output()
	if err != nil || !regexp.MustCompile(`^OpenSSL ([3-9]|[1-9][0-9])`).Match(out) {
		return false
	}
	return exec.Command("openssl", "dgst", "-blake2b512", "-binary", os.DevNull).Run() == nil
}

// tarGz is a release archive holding gs with body.
func tarGz(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "gs", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
