package config

import (
	"os"
	"strings"
	"testing"
)

func TestRuntimeEmailDefaults(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch: t.TempDir(), EmailFrom: "GitStack <notifications@gitstack.sh>"}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.Email.ResendAPIKey != "" {
		t.Errorf("ResendAPIKey = %q, want empty", rt.Config.Email.ResendAPIKey)
	}
	if rt.Config.Email.From != "GitStack <notifications@gitstack.sh>" {
		t.Errorf("From = %q", rt.Config.Email.From)
	}
	if rt.Config.Email.ReplyTo != "" {
		t.Errorf("ReplyTo = %q, want none by default", rt.Config.Email.ReplyTo)
	}
}

func TestRuntimeEmailConfigured(t *testing.T) {
	raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
		StorageScratch: t.TempDir(), ResendAPIKey: " re_abc123 ",
		EmailFrom: "  Acme Git <git@acme.example>  ", EmailReplyTo: " help@acme.example "}
	rt, err := runtimeFromEnv(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Config.Email.ResendAPIKey != "re_abc123" {
		t.Errorf("ResendAPIKey = %q, want whitespace trimmed", rt.Config.Email.ResendAPIKey)
	}
	if rt.Config.Email.From != "Acme Git <git@acme.example>" {
		t.Errorf("From = %q, want whitespace trimmed", rt.Config.Email.From)
	}
	if rt.Config.Email.ReplyTo != "help@acme.example" {
		t.Errorf("ReplyTo = %q, want whitespace trimmed", rt.Config.Email.ReplyTo)
	}
}

// TestRuntimeEmailFromEmptyFallsBackToDefault covers the set-but-empty case
// the envconfig default tag does not: GITSTACK_EMAIL_FROM= (e.g. a
// half-uncommented .env line) must still resolve to the default sender.
func TestRuntimeEmailFromEmptyFallsBackToDefault(t *testing.T) {
	for _, from := range []string{"", "   "} {
		raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
			StorageScratch: t.TempDir(), EmailFrom: from}
		rt, err := runtimeFromEnv(raw, "")
		if err != nil {
			t.Fatalf("EmailFrom=%q: %v", from, err)
		}
		if rt.Config.Email.From != defaultEmailFrom {
			t.Errorf("EmailFrom=%q: From = %q, want default %q", from, rt.Config.Email.From, defaultEmailFrom)
		}
	}
}

// TestRuntimeEmailFromEnvDefault exercises the envconfig default tag:
// with GITSTACK_EMAIL_FROM unset, the sender falls back to the documented
// default so log-only dev mode works with zero configuration.
func TestRuntimeEmailFromEnvDefault(t *testing.T) {
	// t.Setenv registers restoration of the original value; envconfig only
	// applies the default when the variable is truly unset, so unset it.
	t.Setenv("GITSTACK_EMAIL_FROM", "placeholder")
	if err := os.Unsetenv("GITSTACK_EMAIL_FROM"); err != nil {
		t.Fatal(err)
	}
	raw, err := readEnvRuntime()
	if err != nil {
		t.Fatal(err)
	}
	if raw.EmailFrom != "GitStack <notifications@gitstack.sh>" {
		t.Errorf("EmailFrom = %q, want default", raw.EmailFrom)
	}
}

// The support address is the Reply-To unless one is set, so a self-host
// sets one variable.
func TestRuntimeEmailSupportIsReplyToFallback(t *testing.T) {
	for _, tc := range []struct{ replyTo, support, want string }{
		{"", "", ""},
		{"", " support@acme.example ", "support@acme.example"},
		{"replies@acme.example", "support@acme.example", "replies@acme.example"},
	} {
		raw := envRuntime{Port: "8080", SecretKey: "k", Socket: "/tmp/x.sock",
			StorageScratch: t.TempDir(), EmailReplyTo: tc.replyTo, SupportEmail: tc.support}
		rt, err := runtimeFromEnv(raw, "")
		if err != nil {
			t.Fatal(err)
		}
		if rt.Config.Email.ReplyTo != tc.want {
			t.Errorf("reply-to %q, support %q: ReplyTo = %q; want %q", tc.replyTo, tc.support, rt.Config.Email.ReplyTo, tc.want)
		}
		if rt.Config.Email.Support != strings.TrimSpace(tc.support) {
			t.Errorf("Support = %q", rt.Config.Email.Support)
		}
	}
}
