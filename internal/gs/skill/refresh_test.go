package skill

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// oldCopy is what an older gs would have installed: a different skill body
// stamped with its own hash, so it inspects as stamped, unedited, not current.
func oldCopy(version string) []byte {
	body := "---\nname: gitstack\n---\nold skill text\n"
	sum := sha256.Sum256([]byte(body))
	stamp := fmt.Sprintf("<!-- gs-skill: version=%s sha256=%s -->\n", version, hex.EncodeToString(sum[:]))
	return []byte("---\nname: gitstack\n---\n" + stamp + "old skill text\n")
}

func TestInspect(t *testing.T) {
	if in := Inspect(Stamped("0.6.0")); !in.Stamped || in.Version != "0.6.0" || !in.Current || in.Edited {
		t.Errorf("fresh stamp = %+v; want stamped, current, unedited", in)
	}
	if in := Inspect(oldCopy("0.5.1")); !in.Stamped || in.Current || in.Edited {
		t.Errorf("old copy = %+v; want stamped, not current, unedited", in)
	}
	edited := append(Stamped("0.6.0"), []byte("\nlocal note\n")...)
	if in := Inspect(edited); !in.Edited {
		t.Errorf("edited copy = %+v; want edited", in)
	}
	if in := Inspect(Content()); in.Stamped || !in.Current || in.Edited {
		t.Errorf("unstamped current = %+v; want current, unedited", in)
	}
	if in := Inspect([]byte("something else")); in.Current || !in.Edited {
		t.Errorf("unstamped foreign = %+v; want not current, edited", in)
	}
}

func TestMaybeRefresh(t *testing.T) {
	setup := func(t *testing.T, data []byte) (statePath, skillPath string) {
		dir := t.TempDir()
		statePath = filepath.Join(dir, StateFile)
		skillPath = filepath.Join(dir, "skills", Name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(skillPath, data, 0o644); err != nil {
			t.Fatal(err)
		}
		RecordInstall(statePath, skillPath)
		return statePath, skillPath
	}
	now := time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	t.Run("auto refreshes an unedited old copy", func(t *testing.T) {
		statePath, skillPath := setup(t, oldCopy("0.5.1"))
		var out bytes.Buffer
		MaybeRefresh(&out, RefreshOptions{Version: "0.6.0", StatePath: statePath, AutoRefresh: true, Now: clock})
		got, _ := os.ReadFile(skillPath)
		if !bytes.Equal(got, Stamped("0.6.0")) {
			t.Fatal("old copy was not refreshed")
		}
		if !strings.Contains(out.String(), "updated gitstack skill (0.5.1 -> 0.6.0)") {
			t.Errorf("want the update line; got %q", out.String())
		}
	})

	t.Run("opted out only reminds, once a day", func(t *testing.T) {
		statePath, skillPath := setup(t, oldCopy("0.5.1"))
		var out bytes.Buffer
		MaybeRefresh(&out, RefreshOptions{Version: "0.6.0", StatePath: statePath, AutoRefresh: false, Now: clock})
		if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, oldCopy("0.5.1")) {
			t.Fatal("opted-out copy was rewritten")
		}
		if !strings.Contains(out.String(), "is out of date; refresh it with: gs skill install") {
			t.Errorf("want a reminder; got %q", out.String())
		}
		out.Reset()
		MaybeRefresh(&out, RefreshOptions{Version: "0.6.0", StatePath: statePath, AutoRefresh: false, Now: clock})
		if out.Len() != 0 {
			t.Errorf("reminder repeated within a day: %q", out.String())
		}
	})

	t.Run("an edited copy is never rewritten", func(t *testing.T) {
		edited := append(oldCopy("0.5.1"), []byte("my note\n")...)
		statePath, skillPath := setup(t, edited)
		var out bytes.Buffer
		MaybeRefresh(&out, RefreshOptions{Version: "0.6.0", StatePath: statePath, AutoRefresh: true, Now: clock})
		if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, edited) {
			t.Fatal("edited copy was rewritten")
		}
		if !strings.Contains(out.String(), "--force") {
			t.Errorf("want a reminder naming --force; got %q", out.String())
		}
	})

	t.Run("quiet suppresses reminders but a current copy says nothing", func(t *testing.T) {
		statePath, _ := setup(t, oldCopy("0.5.1"))
		var out bytes.Buffer
		MaybeRefresh(&out, RefreshOptions{Version: "0.6.0", StatePath: statePath, Quiet: true, Now: clock})
		if out.Len() != 0 {
			t.Errorf("quiet run printed %q", out.String())
		}
		statePath, _ = setup(t, Stamped("0.6.0"))
		MaybeRefresh(&out, RefreshOptions{Version: "0.6.0", StatePath: statePath, AutoRefresh: true, Now: clock})
		if out.Len() != 0 {
			t.Errorf("current copy printed %q", out.String())
		}
	})

	t.Run("a dev build never touches an installed copy", func(t *testing.T) {
		for _, v := range []string{"dev", "", "0.9.0-SNAPSHOT-abc1234", "devel"} {
			statePath, skillPath := setup(t, oldCopy("0.5.1"))
			var out bytes.Buffer
			MaybeRefresh(&out, RefreshOptions{Version: v, StatePath: statePath, AutoRefresh: true, Now: clock})
			if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, oldCopy("0.5.1")) {
				t.Fatalf("version %q rewrote the installed skill", v)
			}
			if out.Len() != 0 {
				t.Errorf("version %q printed %q", v, out.String())
			}
		}
	})

	t.Run("an older gs never replaces a newer copy", func(t *testing.T) {
		for _, installed := range []string{"0.9.0", "0.8.5", "v1.0.0"} {
			statePath, skillPath := setup(t, oldCopy(installed))
			var out bytes.Buffer
			MaybeRefresh(&out, RefreshOptions{Version: "0.8.4", StatePath: statePath, AutoRefresh: true, Now: clock})
			if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, oldCopy(installed)) {
				t.Fatalf("gs 0.8.4 replaced a copy stamped %s", installed)
			}
			if out.Len() != 0 {
				t.Errorf("gs 0.8.4 over a %s copy printed %q; want silence, not a downgrade hint", installed, out.String())
			}
		}
	})

	t.Run("the same version with other text is left alone", func(t *testing.T) {
		statePath, skillPath := setup(t, oldCopy("0.8.4"))
		var out bytes.Buffer
		MaybeRefresh(&out, RefreshOptions{Version: "0.8.4", StatePath: statePath, AutoRefresh: true, Now: clock})
		if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, oldCopy("0.8.4")) {
			t.Fatal("a same-version copy was rewritten")
		}
		if out.Len() != 0 {
			t.Errorf("same-version copy printed %q", out.String())
		}
	})

	t.Run("a release replaces a dev copy", func(t *testing.T) {
		statePath, skillPath := setup(t, oldCopy("dev"))
		var out bytes.Buffer
		MaybeRefresh(&out, RefreshOptions{Version: "0.8.4", StatePath: statePath, AutoRefresh: true, Now: clock})
		if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, Stamped("0.8.4")) {
			t.Fatal("a dev copy was not replaced by the release")
		}
		if !strings.Contains(out.String(), "(dev -> 0.8.4)") {
			t.Errorf("want the update line; got %q", out.String())
		}
	})

	t.Run("versions compare as numbers", func(t *testing.T) {
		statePath, skillPath := setup(t, oldCopy("0.9.0"))
		MaybeRefresh(io.Discard, RefreshOptions{Version: "0.10.0", StatePath: statePath, AutoRefresh: true, Now: clock})
		if got, _ := os.ReadFile(skillPath); !bytes.Equal(got, Stamped("0.10.0")) {
			t.Fatal("gs 0.10.0 did not replace a 0.9.0 copy")
		}
	})
}

func TestIsRelease(t *testing.T) {
	for v, want := range map[string]bool{
		"0.8.4": true, "v1.2.3": true, "10.20.30": true,
		"dev": false, "": false, "devel": false, "0.8": false,
		"0.9.0-SNAPSHOT-abc1234": false, "0.8.4+dirty": false, "1.2.3.4": false,
	} {
		if got := IsRelease(v); got != want {
			t.Errorf("IsRelease(%q) = %v, want %v", v, got, want)
		}
	}
}
