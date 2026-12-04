package appdb

import (
	"fmt"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/migrations"
)

// TestMigrationsCollateText is the migration lint: every text column an app
// migration declares, the baseline's and every later one's, sorts byte by
// byte (COLLATE "C"). A column without it would sort by the
// database's locale, and a query's order or a < on ids would change with
// no error.
func TestMigrationsCollateText(t *testing.T) {
	files, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no migrations found")
	}
	for _, f := range files {
		b, err := migrations.FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range uncollatedText(string(b)) {
			t.Errorf("%s:%s: declare the column `text COLLATE \"C\"`", f, bad)
		}
	}
}

func TestUncollatedTextFindsBareText(t *testing.T) {
	script := `-- a text comment is fine
CREATE TABLE t (
    a text COLLATE "C" NOT NULL DEFAULT 'some text',
    b TEXT NOT NULL,
    c varchar(20) COLLATE "C",
    d character varying,
    e text COLLATE "default"
);
ALTER TABLE t ADD COLUMN f text;
CREATE FUNCTION g() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE x text; BEGIN RETURN NULL; END;
$$;
CREATE INDEX t_a ON t ((a::text));
`
	got := strings.Join(uncollatedText(script), "; ")
	want := "4: TEXT; 6: character varying; 7: text; 9: text"
	if got != want {
		t.Errorf("uncollatedText = %q, want %q", got, want)
	}
}

var (
	// textTypeRE is a text type, with what may come before and after it:
	// a cast (::text) declares no column, and a column's type is followed
	// by its collation.
	textTypeRE = regexp.MustCompile(`(?i)(::\s*)?\b(text|varchar|character\s+varying|citext)\b(\s*\(\s*\d+\s*\))?(\s+COLLATE\s+"C")?`)
	// skipRE finds what the lint does not read: comments, string literals
	// and dollar-quoted function bodies.
	skipRE = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'|\$\$.*?\$\$`)
	// notNewlineRE blanks what skipRE found, keeping the line count.
	notNewlineRE = regexp.MustCompile(`[^\n]`)
)

// uncollatedText returns "line: type" for each text type in script declared
// without COLLATE "C".
func uncollatedText(script string) []string {
	blank := skipRE.ReplaceAllStringFunc(script, func(s string) string {
		return notNewlineRE.ReplaceAllString(s, " ")
	})
	var out []string
	for _, m := range textTypeRE.FindAllStringSubmatchIndex(blank, -1) {
		cast, collated := m[2] >= 0, m[8] >= 0
		if cast || collated {
			continue
		}
		line := strings.Count(blank[:m[0]], "\n") + 1
		out = append(out, fmt.Sprintf("%d: %s", line, blank[m[4]:m[5]]))
	}
	return out
}
