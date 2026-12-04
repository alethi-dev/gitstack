package gitbehavior

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestProductionGitIsPinned fails when production's git and the probes
// disagree. The Dockerfile pins git to one Debian bookworm package
// (ARG GIT_VERSION), installed once, in the runtime-base stage the runtime
// image builds on and the probes run in (.github/git-probes.sh). Every probe
// here pins that package's upstream release (pinnedGit). A new git, or a new
// base image, may change the hook traffic the cloud storage commit point
// relies on: follow docs/operations/git-upgrade.md, which runs these probes
// on the new git before pinnedGit and the Dockerfile move together.
func TestProductionGitIsPinned(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	// One instruction per line: join the backslash-newline continuations.
	body := strings.ReplaceAll(string(raw), "\\\n", " ")

	// Stages: [start offset, image, name].
	froms := regexp.MustCompile(`(?m)^FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?`).FindAllStringSubmatchIndex(body, -1)
	if len(froms) == 0 {
		t.Fatal("Dockerfile has no FROM line")
	}
	stage := func(i int) (image, name string) {
		m := froms[i]
		image = body[m[2]:m[3]]
		if m[4] >= 0 {
			name = body[m[4]:m[5]]
		}
		return image, name
	}
	base := -1
	for i := range froms {
		if image, name := stage(i); name == "runtime-base" {
			if image != "debian:bookworm-slim" {
				t.Fatalf("runtime-base stage is FROM %s; the git behavior probes pin bookworm's git %s", image, pinnedGit)
			}
			base = i
		}
	}
	if base < 0 {
		t.Fatal("Dockerfile has no runtime-base stage; .github/git-probes.sh runs the probes in it")
	}
	// The last stage is the runtime image.
	if image, _ := stage(len(froms) - 1); image != "runtime-base" {
		t.Fatalf("the runtime image (last stage) is FROM %s, want runtime-base, where production's git is installed", image)
	}

	// One global pin, e.g. 1:2.39.5-0+deb12u3: epoch, upstream version,
	// Debian revision. Its upstream version is what the probes pin.
	pins := regexp.MustCompile(`(?m)^ARG GIT_VERSION=(\S+)$`).FindAllStringSubmatch(body, -1)
	if len(pins) != 1 {
		t.Fatalf("Dockerfile has %d ARG GIT_VERSION=<version> lines, want 1", len(pins))
	}
	m := regexp.MustCompile(`^(?:\d+:)?(\d+\.\d+\.\d+)-[0-9A-Za-z.+~]+$`).FindStringSubmatch(pins[0][1])
	if m == nil {
		t.Fatalf("GIT_VERSION %q is not an exact Debian package version", pins[0][1])
	}
	if m[1] != pinnedGit {
		t.Fatalf("Dockerfile pins git %s (%s) but the probes pin %s: run the probes on the new git and update pinnedGit (docs/operations/git-upgrade.md)", m[1], pins[0][1], pinnedGit)
	}

	// git is installed exactly once, pinned, in runtime-base.
	baseStart, baseEnd := froms[base][0], len(body)
	if base+1 < len(froms) {
		baseEnd = froms[base+1][0]
	}
	installs := regexp.MustCompile(`(?m)^[^#\n]*\bapt(-get)?\b.*\binstall\b.*$`).FindAllStringIndex(body, -1)
	pinned := 0
	for _, at := range installs {
		cmd := body[at[0]:at[1]]
		for _, f := range strings.Fields(cmd) {
			switch pkg := strings.Trim(f, `"'`); {
			case pkg == "git=${GIT_VERSION}" && at[0] >= baseStart && at[0] < baseEnd:
				pinned++
			case pkg == "git" || strings.HasPrefix(pkg, "git="):
				t.Errorf("Dockerfile installs %s outside the runtime-base pin; only runtime-base installs git, as \"git=${GIT_VERSION}\": %s", f, cmd)
			}
		}
	}
	if pinned != 1 {
		t.Errorf("runtime-base installs the pinned git %d times, want 1", pinned)
	}
}
