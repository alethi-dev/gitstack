package settings_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// noEnv is an environment with no variables set.
func noEnv(string) (string, bool) { return "", false }

func TestStoreKeepsAndSealsValues(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	st, err := settings.Open(ctx, sqlDB, "key-one", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if v, src := st.Get(settings.SignupMode); v != "" || src != settings.Unset {
		t.Fatalf("fresh Get = %q, %v; want unset", v, src)
	}
	var changed []settings.Name
	st.OnChange(func(names []settings.Name) { changed = append(changed, names...) })
	if err := st.Set(ctx, map[settings.Name]string{
		settings.SignupMode:            "open",
		settings.GitHubAppClientSecret: "s3cret",
	}, "01ADMIN"); err != nil {
		t.Fatal(err)
	}
	if len(changed) != 2 {
		t.Errorf("OnChange saw %v; want both names", changed)
	}
	if v, src := st.Get(settings.GitHubAppClientSecret); v != "s3cret" || src != settings.Stored {
		t.Errorf("Get secret = %q, %v; want the stored value", v, src)
	}

	// The secret is sealed at rest; the plain setting is not.
	var stored string
	var sealed bool
	if err := sqlDB.QueryRow(`SELECT value, sealed FROM server_settings WHERE name = $1`, string(settings.GitHubAppClientSecret)).Scan(&stored, &sealed); err != nil {
		t.Fatal(err)
	}
	if !sealed || strings.Contains(stored, "s3cret") {
		t.Errorf("stored secret = %q (sealed %v); want it sealed", stored, sealed)
	}

	// A second Open, as a restart is, reads both back.
	again, err := settings.Open(ctx, sqlDB, "key-one", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if again.Value(settings.SignupMode) != "open" || again.Value(settings.GitHubAppClientSecret) != "s3cret" {
		t.Errorf("after reopen: %q, %q", again.Value(settings.SignupMode), again.Value(settings.GitHubAppClientSecret))
	}

	// "" deletes.
	if err := again.Set(ctx, map[settings.Name]string{settings.SignupMode: ""}, "01ADMIN"); err != nil {
		t.Fatal(err)
	}
	if _, src := again.Get(settings.SignupMode); src != settings.Unset {
		t.Errorf("after delete, source = %v; want unset", src)
	}
}

// TestOpenRefusesAnotherKey is the boot check: a sealed setting that does
// not open under this GITSTACK_SECRET_KEY refuses, naming the setting.
func TestOpenRefusesAnotherKey(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	st, err := settings.Open(ctx, sqlDB, "key-one", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(ctx, map[settings.Name]string{settings.GitHubAppPrivateKey: "pem"}, ""); err != nil {
		t.Fatal(err)
	}
	_, err = settings.Open(ctx, sqlDB, "key-two", settings.Options{Env: noEnv})
	var oe *settings.OpenError
	if !errors.As(err, &oe) || !strings.Contains(err.Error(), string(settings.GitHubAppPrivateKey)) || !strings.Contains(err.Error(), "GITSTACK_SECRET_KEY") {
		t.Fatalf("Open under another key = %v; want an OpenError naming the setting", err)
	}
}

// TestSealedValueOpensOnlyAsItsSetting: a sealed value copied to another
// setting's row does not open there.
func TestSealedValueOpensOnlyAsItsSetting(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	st, err := settings.Open(ctx, sqlDB, "key-one", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(ctx, map[settings.Name]string{settings.GitHubAppClientSecret: "client"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO server_settings (name, value, sealed, updated_at)
		SELECT $1, value, sealed, updated_at FROM server_settings WHERE name = $2`,
		string(settings.GitHubAppWebhookSecret), string(settings.GitHubAppClientSecret)); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Open(ctx, sqlDB, "key-one", settings.Options{Env: noEnv}); err == nil || !strings.Contains(err.Error(), string(settings.GitHubAppWebhookSecret)) {
		t.Fatalf("Open with a moved sealed value = %v; want a refusal naming %s", err, settings.GitHubAppWebhookSecret)
	}
}

// TestEnvDecides: a setting's env variable, when set, is its value, and a
// write to it is refused; set but empty counts as unset.
func TestEnvDecides(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	env := map[string]string{"GITSTACK_SIGNUP_MODE": "allowlist", "GITSTACK_USAGE_PING": " "}
	st, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}})
	if err != nil {
		t.Fatal(err)
	}
	if v, src := st.Get(settings.SignupMode); v != "allowlist" || src != settings.Env {
		t.Errorf("Get = %q, %v; want env's", v, src)
	}
	if err := st.Set(ctx, map[settings.Name]string{settings.SignupMode: "open"}, ""); !errors.Is(err, settings.ErrSetByEnv) {
		t.Errorf("Set over env = %v; want ErrSetByEnv", err)
	}
	if err := st.Set(ctx, map[settings.Name]string{settings.UsagePing: "on"}, ""); err != nil {
		t.Errorf("Set under an empty variable = %v; want it stored", err)
	}
	if err := st.Set(ctx, map[settings.Name]string{"nope": "x"}, ""); !errors.Is(err, settings.ErrUnknown) {
		t.Errorf("Set of an unknown name = %v; want ErrUnknown", err)
	}
}

func TestEnsureKeepsTheFirstValue(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	st, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.Ensure(ctx, settings.InstanceID, "one")
	if err != nil || first != "one" {
		t.Fatalf("Ensure = %q, %v", first, err)
	}
	other, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := other.Ensure(ctx, settings.InstanceID, "two"); err != nil || v != "one" {
		t.Fatalf("second Ensure = %q, %v; want the first value", v, err)
	}
}

// The hosted trial of private repos is off until an admin stores "on", and
// off again when they store "off".
func TestPrivateTrialOn(t *testing.T) {
	var none *settings.Store
	if none.PrivateTrialOn() {
		t.Fatal("a nil store reads as on")
	}
	ctx := context.Background()
	s, err := settings.Open(ctx, dbtest.Open(t), "key", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if s.PrivateTrialOn() {
		t.Fatal("on by default")
	}
	for _, tc := range []struct {
		value string
		want  bool
	}{{"on", true}, {"off", false}, {"on", true}, {"", false}} {
		if err := s.Set(ctx, map[settings.Name]string{settings.PrivateTrial: tc.value}, "01ADMIN"); err != nil {
			t.Fatal(err)
		}
		if got := s.PrivateTrialOn(); got != tc.want {
			t.Errorf("after storing %q: on = %v; want %v", tc.value, got, tc.want)
		}
	}
}

// Visitors get the original homepage until an admin stores "factory", and
// again when they store anything else.
func TestHomepageShown(t *testing.T) {
	var none *settings.Store
	if got := none.HomepageShown(); got != settings.HomepageOriginal {
		t.Fatalf("a nil store shows %q", got)
	}
	ctx := context.Background()
	s, err := settings.Open(ctx, dbtest.Open(t), "key", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.HomepageShown(); got != settings.HomepageOriginal {
		t.Fatalf("shows %q by default", got)
	}
	for _, tc := range []struct{ value, want string }{
		{settings.HomepageFactory, settings.HomepageFactory},
		{settings.HomepageOriginal, settings.HomepageOriginal},
		{settings.HomepageFactory, settings.HomepageFactory},
		{"other", settings.HomepageOriginal},
		{"", settings.HomepageOriginal},
	} {
		if err := s.Set(ctx, map[settings.Name]string{settings.Homepage: tc.value}, "01ADMIN"); err != nil {
			t.Fatal(err)
		}
		if got := s.HomepageShown(); got != tc.want {
			t.Errorf("after storing %q: shows %q; want %q", tc.value, got, tc.want)
		}
	}
}

// The signup mode the server enforces: env's variable over the stored
// mode, and closed when neither sets one.
func TestSignupMode(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	st, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if mode, src := st.SignupMode(); mode != "closed" || src != settings.Unset {
		t.Errorf("unset: %s, %v", mode, src)
	}
	if err := st.Set(ctx, map[settings.Name]string{settings.SignupMode: "open"}, "01ADMIN"); err != nil {
		t.Fatal(err)
	}
	if mode, src := st.SignupMode(); mode != "open" || src != settings.Stored {
		t.Errorf("stored: %s, %v", mode, src)
	}
	if w := st.PasskeySignupWarning(config.AuthConfig{PasskeySignup: true}); !strings.Contains(w, "Admin > Server") {
		t.Errorf("stored open warning %q", w)
	}
	byEnv, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: func(k string) (string, bool) {
		return "closed", k == "GITSTACK_SIGNUP_MODE"
	}})
	if err != nil {
		t.Fatal(err)
	}
	if mode, src := byEnv.SignupMode(); mode != "closed" || src != settings.Env {
		t.Errorf("env over stored: %s, %v", mode, src)
	}
}

// Current reads what the database holds now: a value another server
// stored after this one loaded, a delete, and a sealed value opened. Its
// env variable still decides.
func TestCurrentReadsTheDatabaseNow(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	here, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	there, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	if v, src, err := here.Current(ctx, settings.UsagePing); err != nil || v != "" || src != settings.Unset {
		t.Fatalf("Current before any write = %q, %v, %v", v, src, err)
	}
	if err := there.Set(ctx, map[settings.Name]string{settings.UsagePing: "on", settings.GitHubAppClientSecret: "s3cret"}, ""); err != nil {
		t.Fatal(err)
	}
	if v := here.Value(settings.UsagePing); v != "" {
		t.Fatalf("the loaded value moved to %q; the test needs it stale", v)
	}
	if v, src, err := here.Current(ctx, settings.UsagePing); err != nil || v != "on" || src != settings.Stored {
		t.Errorf("Current after the other server's write = %q, %v, %v; want on, Stored", v, src, err)
	}
	if v, _, err := here.Current(ctx, settings.GitHubAppClientSecret); err != nil || v != "s3cret" {
		t.Errorf("Current of a sealed setting = %q, %v; want it opened", v, err)
	}
	if err := there.Set(ctx, map[settings.Name]string{settings.UsagePing: ""}, ""); err != nil {
		t.Fatal(err)
	}
	if v, src, err := here.Current(ctx, settings.UsagePing); err != nil || v != "" || src != settings.Unset {
		t.Errorf("Current after a delete = %q, %v, %v; want unset", v, src, err)
	}
	byEnv, err := settings.Open(ctx, sqlDB, "k", settings.Options{Env: func(k string) (string, bool) {
		return "off", k == "GITSTACK_USAGE_PING"
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := there.Set(ctx, map[settings.Name]string{settings.UsagePing: "on"}, ""); err != nil {
		t.Fatal(err)
	}
	if v, src, err := byEnv.Current(ctx, settings.UsagePing); err != nil || v != "off" || src != settings.Env {
		t.Errorf("Current under its env variable = %q, %v, %v; want env's off", v, src, err)
	}
	if _, _, err := here.Current(ctx, "nope"); !errors.Is(err, settings.ErrUnknown) {
		t.Errorf("Current of an unknown name = %v; want ErrUnknown", err)
	}
}
