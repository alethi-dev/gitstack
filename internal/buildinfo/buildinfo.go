package buildinfo

import "runtime"

// Version, Build, Commit, Date and BuiltBy are stamped at link time with
// -X. The gs CLI gets a semver Version from goreleaser. The server image
// gets Build, YYYY.MM.DD.<sha7> (UTC build date plus short commit), from the
// Dockerfile, which makes Version Release plus that build metadata, such as
// "0.10.1+2026.11.01.a1b2c3d". Unstamped builds (go build, go run, the
// sandbox) keep these defaults.
var (
	Version = "dev"
	Build   = ""
	Commit  = "unknown"
	Date    = "unknown"
	BuiltBy = "source"
)

func init() {
	Version = resolveVersion(Version, Build)
}

// resolveVersion is the version a binary reports: version when it was
// stamped, else Release with build as its semver build metadata when build
// was stamped, else the unstamped default.
func resolveVersion(version, build string) string {
	if (version == "" || version == "dev") && build != "" {
		return Release + "+" + build
	}
	return version
}

// Stamped reports whether this binary carries a link-time version stamp
// rather than the unstamped "dev" default.
func Stamped() bool {
	return Version != "" && Version != "dev"
}

func GoVersion() string {
	return runtime.Version()
}

func Platform() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}
