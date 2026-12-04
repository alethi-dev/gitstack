//go:build mage

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/magefiles/cmd"
	"github.com/pkg/errors"
)

// s3TestFile holds the credentials `mage storage s3test` runs the S3
// contract suite with, one KEY=VALUE per line. It lives outside every
// checkout, so no worktree can commit it, and every worktree finds it.
func s3TestFile() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "gitstack", "s3-test.env")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "gitstack", "s3-test.env")
}

// The keys of s3TestFile. Each becomes the GITSTACK_TEST_S3_* variable
// internal/storage/objstore/s3_test.go reads.
var s3TestKeys = []struct{ key, env, note string }{
	{"ENDPOINT", "GITSTACK_TEST_S3_ENDPOINT", "the bucket's https endpoint, e.g. https://t3.storage.dev"},
	{"BUCKET", "GITSTACK_TEST_S3_BUCKET", "an existing test bucket (never a production one); the suite lists it and writes under t/"},
	{"REGION", "GITSTACK_TEST_S3_REGION", "auto for Tigris and R2"},
	{"PATH_STYLE", "GITSTACK_TEST_S3_PATH_STYLE", "false for Tigris"},
	{"ACCESS_KEY", "GITSTACK_TEST_S3_ACCESS_KEY", "a key limited to the test bucket"},
	{"SECRET_KEY", "GITSTACK_TEST_S3_SECRET_KEY", "its secret"},
}

// s3ContractTests are the tests that talk to the bucket; the rest of
// -run TestS3 use an in-process fake.
const s3ContractTests = `TestS3(Contract|ListPages|PrefixesAreSeparate|BucketRefusesDamagedBytes|BadCredentials)$`

// storageS3Test runs the S3 contract suite against a provider's test
// bucket with the credentials in s3TestFile, so no key is typed on a
// command line or kept in shell history. Extra args go to go test.
func storageS3Test(ctx context.Context, rest []string) error {
	path := s3TestFile()
	var need []string
	for _, k := range s3TestKeys {
		need = append(need, k.key)
	}
	vals, missing, err := settingsFile(path, need...)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "%s is missing %s. Create it (chmod 600) with:\n\n", path, strings.Join(missing, ", "))
		for _, k := range s3TestKeys {
			fmt.Fprintf(&b, "%s=          # %s\n", k.key, k.note)
		}
		return errors.New(b.String())
	}
	root, err := repoRoot(ctx)
	if err != nil {
		return err
	}
	env := []string{"CI=1"} // an unreachable bucket fails rather than skips
	for _, k := range s3TestKeys {
		env = append(env, k.env+"="+vals[k.key])
	}
	fmt.Printf("s3test: %s bucket %s (credentials from %s)\n", vals["ENDPOINT"], vals["BUCKET"], path)
	args := append([]string{"test", "./internal/storage/objstore/", "-count=1", "-v", "-run", s3ContractTests}, rest...)
	return cmd.Run(ctx, cmd.WithCMD("go", args...), cmd.WithDir(root), cmd.WithEnv(env...))
}
