package buildinfo

// Release is the release line this source belongs to: the version of the
// last release cut from it, or of the one being cut. A release starts with
// a review that sets it, and the release workflow refuses a version that
// differs (docs/design/2026-11-01-releases.md). Hosted builds of main
// between releases report it with their build metadata, so a server built
// from main after 0.10.1 is "0.10.1+<date>.<sha7>".
//
// MinClient and MinServer are the floors each side holds the other to.
// The release review moves them, never down, and the release workflow
// (cmd/releasetool) refuses either above X.(Y-1).0 for Release X.Y.Z, so a
// gs works with a server one minor behind it and a server serves a gs one
// minor behind it. Neither ever names the release being cut, so a new gs
// never refuses hosted, which already runs that release or later.
const (
	Release = "0.22.1"
	// MinClient is the oldest gs this server serves. The server's floor
	// is the higher of it and GITSTACK_MIN_CLIENT_VERSION.
	MinClient = "0.18.0"
	// MinServer is the oldest server this gs talks to.
	MinServer = "0.9.0"
)
