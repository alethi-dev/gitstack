package buildinfo

import _ "embed"

// SigningKey is the minisign public key file (minisign.pub) that release
// checksums are signed with: an "untrusted comment:" line, then the key.
// `releasetool pubkey`, in the release workflow's sign job, checks each
// signature against it before a release is published. gs itself verifies
// releases through the key list in package release (internal/releasetrust;
// docs/design/2026-11-01-releases.md, "Signing key").
//
//go:embed minisign.pub
var SigningKey string
