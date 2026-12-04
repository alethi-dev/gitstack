package health

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every alarm has its row in the runbook's alarm table, and the alarms the
// PostHog alert leaves out are real alarm names (the alert covers any
// alarm not on that list, so a new alarm needs no change there).
func TestStorageAlarmsDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../docs/operations/storage.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, a := range StorageAlarms {
		if !strings.Contains(doc, "| `"+a+"` |") {
			t.Errorf("alarm %s has no row in the runbook's alarm table", a)
		}
	}
	m := regexp.MustCompile(`x NOT IN \(([^)]*)\)`).FindStringSubmatch(doc)
	if m == nil {
		t.Fatal("the runbook has no alert series (x NOT IN (...))")
	}
	for _, q := range strings.Split(m[1], ",") {
		a := strings.Trim(strings.TrimSpace(q), "'")
		if a != "" && !slices.Contains(StorageAlarms, a) {
			t.Errorf("the alert leaves out %q, which is not an alarm", a)
		}
	}
}
