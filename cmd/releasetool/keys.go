package main

import (
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
)

// Keys checks the release key list compiled into this build (package
// release): it must verify against the root key, and it must name the
// signing key in internal/buildinfo/minisign.pub, the one the sign job
// checks the environment's key against. Otherwise a release would be
// signed by a key gs update does not trust. The placeholders are refused.
func Keys(trust releasetrust.Trust, signingKeyFile string) (releasetrust.KeyList, error) {
	if err := trust.Err(); err != nil {
		return releasetrust.KeyList{}, err
	}
	key, err := PublicKey(signingKeyFile)
	if err != nil {
		return releasetrust.KeyList{}, fmt.Errorf("%s holds no release signing key: %w", signingKeyFile, err)
	}
	list := trust.Floor()
	if !slices.Contains(list.Keys(), key) {
		return releasetrust.KeyList{}, fmt.Errorf("release key list %d does not name the signing key %s from %s", list.Version, key, signingKeyFile)
	}
	return list, nil
}

func runKeys(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("keys", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	list, err := Keys(releasetrust.Compiled(), signingKey)
	if err != nil {
		fmt.Fprintf(stderr, "refusing to release: %v. Commit the root key and a key list it signed "+
			"in release/ first (docs/operations/releasing.md, \"Root key\")\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "release key list %d verifies against the root key and names the signing key\n", list.Version)
	return 0
}
