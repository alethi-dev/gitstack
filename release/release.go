// Package release holds the keys gs and the server's update check trust
// releases with (docs/design/2026-11-01-releases.md, "Root key and the key
// list"):
//
//   - root.pub, the root key's minisign public key. The root key signs only
//     the key list and never goes into GitHub or CI.
//   - keys.json, the key list: {"version": N, "signing_keys": [...]}, the
//     minisign public keys whose signature over a release's checksums file
//     makes the release trusted. version only ever goes up.
//   - keys.json.minisig, the root key's signature over keys.json.
//
// Every release attaches keys.json and its signature (.goreleaser.yml), so
// a gs built before a signing key rotation learns the new list from the
// releases. The copy compiled in here is the floor: a gs never trusts a
// list older than it. internal/releasetrust reads and verifies all three.
//
// A root key or key list that does not verify fails closed: gs update and
// the update check trust no release, and `releasetool keys` refuses, so
// the release workflow publishes nothing.
package release

import _ "embed"

// RootKey is root.pub: an "untrusted comment:" line, then the key.
//
//go:embed root.pub
var RootKey string

// KeyList is keys.json, byte for byte as the root key signed it.
//
//go:embed keys.json
var KeyList []byte

// KeyListSig is keys.json.minisig, the root key's signature over KeyList.
//
//go:embed keys.json.minisig
var KeyListSig []byte

// Asset names of the key list and its signature on every release.
const (
	KeyListAsset    = "keys.json"
	KeyListSigAsset = "keys.json.minisig"
)
