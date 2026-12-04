package config

import (
	"strings"
	"testing"
)

// The app tables and the review data need a database URL. No value stops
// the server: one it cannot use is named in ConfigError, never with the
// URL's value.
func TestAppDBFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name      string
		raw       envRuntime
		want      AppDBConfig
		configErr string
	}{
		{name: "a URL", raw: envRuntime{StorageDatabaseURL: " postgres://u:p@h/db "},
			want: AppDBConfig{DatabaseURL: "postgres://u:p@h/db"}},
		{name: "a keyword=value string", raw: envRuntime{StorageDatabaseURL: "host=db user=u"},
			want: AppDBConfig{DatabaseURL: "host=db user=u"}},
		{name: "no URL", raw: envRuntime{},
			configErr: "GITSTACK_DATABASE_URL is not set"},
		{name: "a URL of another kind", raw: envRuntime{StorageDatabaseURL: "mysql://u:secret@h/db"},
			configErr: "GITSTACK_DATABASE_URL is not a postgres:// URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := appDBFromEnv(tc.raw)
			if tc.configErr != "" {
				if !strings.Contains(got.ConfigError, tc.configErr) {
					t.Fatalf("ConfigError = %q, want it to contain %q", got.ConfigError, tc.configErr)
				}
				if got.DatabaseURL != "" || strings.Contains(got.ConfigError, "secret") {
					t.Errorf("a refused setting kept or quoted the URL: %+v", got)
				}
				return
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
