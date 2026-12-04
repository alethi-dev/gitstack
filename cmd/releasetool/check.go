package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// Source is what the source being released says about itself: its
// release line and the floors each side holds the other to
// (internal/buildinfo/release.go).
type Source struct {
	Release   string
	MinClient string
	MinServer string
}

// source is the source this tool was built from, which in the release
// workflow is the commit being released.
var source = Source{Release: buildinfo.Release, MinClient: buildinfo.MinClient, MinServer: buildinfo.MinServer}

// Floors are a published release's floors, from its compat.json asset.
type Floors struct {
	MinClient string `json:"min_client"`
	MinServer string `json:"min_server"`
}

var plainVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Check applies the release rules (docs/design/2026-11-01-releases.md):
//
//   - version is plain X.Y.Z, equals the source's Release (bumped by the
//     release review), and is newer than every published release;
//   - MinClient and MinServer are each plain and at most X.(Y-1).0, so gs
//     X.Y works with servers X.Y and X.(Y-1) and server X.Y serves gs
//     X.(Y-1); for X.0 the cap is the previous major's last minor;
//   - neither floor goes down from prev, the newest published release's
//     floors (nil when it published none, as no release up to 0.10.x did).
//
// published are release tags, with or without the v.
func Check(version string, src Source, published []string, prev *Floors) error {
	if !plainVersion.MatchString(version) {
		return fmt.Errorf("%q is not a plain X.Y.Z version", version)
	}
	if version != src.Release {
		return fmt.Errorf("the source says Release = %q in internal/buildinfo/release.go; "+
			"land a review that sets it to %q, then release again", src.Release, version)
	}
	for _, tag := range published {
		v := strings.TrimPrefix(tag, "v")
		if protocol.Compare(version, v) <= 0 {
			return fmt.Errorf("%s is already published, and %s is not newer", tag, version)
		}
	}
	limit, err := floorCap(version, published)
	if err != nil {
		return err
	}
	for _, f := range []struct{ name, value, prev string }{
		{"MinClient", src.MinClient, prevFloor(prev, true)},
		{"MinServer", src.MinServer, prevFloor(prev, false)},
	} {
		if !plainVersion.MatchString(f.value) {
			return fmt.Errorf("the source says %s = %q in internal/buildinfo/release.go, which is not a plain X.Y.Z version", f.name, f.value)
		}
		if protocol.Compare(f.value, limit) > 0 {
			return fmt.Errorf("the source says %s = %q, above %s: release %s must work with %s one minor behind it; "+
				"set %s to at most %s in internal/buildinfo/release.go", f.name, f.value, limit, version, otherSide(f.name), f.name, limit)
		}
		if f.prev != "" && protocol.Compare(f.value, f.prev) < 0 {
			return fmt.Errorf("the source says %s = %q, below %s, the previous release's: a floor never goes down", f.name, f.value, f.prev)
		}
	}
	return nil
}

func otherSide(floor string) string {
	if floor == "MinClient" {
		return "a gs"
	}
	return "a server"
}

func prevFloor(prev *Floors, client bool) string {
	switch {
	case prev == nil:
		return ""
	case client:
		return prev.MinClient
	}
	return prev.MinServer
}

// floorCap is the highest floor release version (X.Y.Z) may carry:
// X.(Y-1).0, or for X.0.Z the previous major's newest minor among the
// published releases, (X-1).L.0.
func floorCap(version string, published []string) (string, error) {
	parts := strings.Split(version, ".")
	major, _ := strconv.Atoi(parts[0])
	minor, _ := strconv.Atoi(parts[1])
	if minor > 0 {
		return fmt.Sprintf("%d.%d.0", major, minor-1), nil
	}
	last := -1
	for _, tag := range published {
		p := strings.Split(strings.TrimPrefix(tag, "v"), ".")
		if len(p) < 2 {
			continue
		}
		maj, err1 := strconv.Atoi(p[0])
		min, err2 := strconv.Atoi(p[1])
		if err1 == nil && err2 == nil && maj == major-1 && min > last {
			last = min
		}
	}
	if last < 0 {
		return "", fmt.Errorf("%s starts a major version, and no %d.x release is published to cap its floors at", version, major-1)
	}
	return fmt.Sprintf("%d.%d.0", major-1, last), nil
}

// newest is the newest of the published releases by semver, or nil.
func newest(published []Release) *Release {
	var best *Release
	for i := range published {
		if best == nil || protocol.Compare(strings.TrimPrefix(published[i].Tag, "v"), strings.TrimPrefix(best.Tag, "v")) > 0 {
			best = &published[i]
		}
	}
	return best
}

// compatAsset is the name of a release's compat.json asset.
func compatAsset(tag string) string {
	return "gitstack_" + strings.TrimPrefix(tag, "v") + "_compat.json"
}
