package objstore

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// URLEnv names the store the server's storage core uses.
const URLEnv = "GITSTACK_OBJSTORE"

// Open opens the store a GITSTACK_OBJSTORE value names:
//
//   - file:///path is a Dir at /path, for the sandbox and tests.
//   - s3://bucket or s3://bucket/prefix/ is an S3 bucket, configured from
//     the usual variables, read through getenv: AWS_ACCESS_KEY_ID,
//     AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN, AWS_REGION (or
//     AWS_DEFAULT_REGION), and AWS_ENDPOINT_URL_S3 (or AWS_ENDPOINT_URL)
//     for a service other than AWS. With an endpoint the bucket is
//     addressed path-style unless the URL says ?path_style=false.
func Open(raw string, getenv func(string) string) (Store, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("objstore: bad %s %q: %w", URLEnv, raw, err)
	}
	switch u.Scheme {
	case "file":
		if u.Host != "" || u.Path == "" {
			return nil, fmt.Errorf("objstore: bad %s %q: want file:///absolute/path", URLEnv, raw)
		}
		return NewDir(u.Path)
	case "s3":
		cfg := S3Config{
			Bucket:          u.Host,
			Prefix:          strings.TrimPrefix(u.Path, "/"),
			AccessKeyID:     getenv("AWS_ACCESS_KEY_ID"),
			SecretAccessKey: getenv("AWS_SECRET_ACCESS_KEY"),
			SessionToken:    getenv("AWS_SESSION_TOKEN"),
			Region:          firstSet(getenv, "AWS_REGION", "AWS_DEFAULT_REGION"),
			Endpoint:        firstSet(getenv, "AWS_ENDPOINT_URL_S3", "AWS_ENDPOINT_URL"),
		}
		cfg.PathStyle = cfg.Endpoint != ""
		if v := u.Query().Get("path_style"); v != "" {
			ps, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("objstore: bad %s %q: path_style=%q", URLEnv, raw, v)
			}
			cfg.PathStyle = ps
		}
		return NewS3(cfg)
	default:
		return nil, fmt.Errorf("objstore: bad %s %q: want file:// or s3://", URLEnv, raw)
	}
}

func firstSet(getenv func(string) string, names ...string) string {
	for _, n := range names {
		if v := getenv(n); v != "" {
			return v
		}
	}
	return ""
}
