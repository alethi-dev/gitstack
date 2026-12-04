package selfupdate

import (
	"path/filepath"
	"strings"
)

// Owner is what installed the running gs, and so what upgrades it.
type Owner string

// The owners. OwnerSelf is a gs gs update replaces itself: one from the
// install script or a release archive.
const (
	OwnerSelf     Owner = ""
	OwnerHomebrew Owner = "homebrew"
	OwnerScoop    Owner = "scoop"
	OwnerPackage  Owner = "package"
	OwnerSource   Owner = "source"
)

// packagePath is where the .deb and .rpm install gs (.goreleaser.yml,
// nfpms bindir).
const packagePath = "/usr/bin/gs"

// releasesPage is where the .deb and .rpm of the newest release are.
const releasesPage = "https://github.com/alethi-dev/gitstack-releases/releases/latest"

// DetectOwner says what installed the gs at exe, a path with its symlinks
// resolved, on goos. An unstamped build was built from source.
func DetectOwner(exe, goos string, stamped bool) Owner {
	switch {
	case !stamped:
		return OwnerSource
	case goos == "windows":
		return OwnerScoop
	case strings.Contains(filepath.ToSlash(exe), "/Cellar/"):
		return OwnerHomebrew
	case filepath.ToSlash(exe) == packagePath:
		return OwnerPackage
	}
	return OwnerSelf
}

// Instruction is how to upgrade a gs the owner installed, for a person to
// run; "" for OwnerSelf.
func (o Owner) Instruction() string {
	switch o {
	case OwnerHomebrew:
		return "Homebrew installed this gs. Upgrade it with: brew upgrade alethi-dev/tap/gs"
	case OwnerScoop:
		return "On Windows, upgrade gs with Scoop: scoop update gs"
	case OwnerPackage:
		return "A .deb or .rpm package installed this gs. Get the new package from " + releasesPage
	case OwnerSource:
		return "This gs was built from source, so gs update does not replace it. Build the version you want, or install a release from https://gitstack.sh/install.sh"
	}
	return ""
}
