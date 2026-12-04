package redact

import "testing"

func TestSecretVar(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        bool
	}{
		{"GITSTACK_SECRET_KEY", "x", true},
		{"AWS_SECRET_ACCESS_KEY", "x", true},
		{"RAILWAY_TOKEN", "x", true},
		{"GITSTACK_DATABASE_URL", "host=db password=p", true},
		{"GITSTACK_REDIS_URL", "redis://u:p@h:6379", true},
		{"GITSTACK_REDIS_URL", "redis://h:6379", false},
		{"GITSTACK_STORAGE", "shadow", false},
		{"RAILWAY_ENVIRONMENT_NAME", "production", false},
		{"GITSTACK_OBJSTORE", "s3://bucket/prefix/", false},
		{"BUILDKITE_SSH_KEYSCAN", "true", false},
		{"SOME_KEY_ENABLED", " Off ", false},
		{"GITSTACK_SECRET_KEY", "true-ish-but-secret", true},
	} {
		if got := SecretVar(tc.name, tc.value); got != tc.want {
			t.Errorf("SecretVar(%s, %s) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
}

func TestValues(t *testing.T) {
	vars := map[string]string{
		"GITSTACK_SECRET_KEY":   " padded-secret ",
		"A_TOKEN":               "abcdef",
		"B_TOKEN":               "abcdefgh",
		"GITSTACK_STORAGE":      "shadow",
		"GITSTACK_DATABASE_URL": "postgres://u:pw@db/x",
		"BUILDKITE_SSH_KEYSCAN": "true",
	}
	in := "x abcdefgh y abcdef z padded-secret | ' padded-secret ' shadow production postgres://u:pw@db/x DEV_AUTH=true"
	want := "x <B_TOKEN> y <A_TOKEN> z<GITSTACK_SECRET_KEY>| '<GITSTACK_SECRET_KEY>' shadow production <GITSTACK_DATABASE_URL> DEV_AUTH=true"
	if got := Values(in, vars); got != want {
		t.Fatalf("Values:\n got %q\nwant %q", got, want)
	}
}
