package server_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/views"
)

// collectJSONFields walks t recursively, recording every json tag name on
// every struct reachable through fields, slices, maps, and pointers. This
// makes the contract test self-extending: a new field on any wire struct
// is checked without editing the test.
func collectJSONFields(t reflect.Type, seen map[reflect.Type]bool, out map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if tag == "-" {
			continue
		}
		if tag != "" {
			out[tag] = true
		}
		collectJSONFields(f.Type, seen, out)
	}
}

// TestAggregateContract_GoFieldsPresentInTS pins every json field reachable
// from the aggregate wire root against ui/widgets/shared/api-types.ts. It
// catches the "Go gained a field the TS types don't know about" direction;
// the TS side failing to *read* a removed field is caught by vitest/e2e.
func TestAggregateContract_GoFieldsPresentInTS(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "widgets", "shared", "api-types.ts"))
	if err != nil {
		t.Fatalf("read api-types.ts: %v", err)
	}
	ts := string(b)

	fields := map[string]bool{}
	collectJSONFields(reflect.TypeOf(aggregate.Aggregate{}), map[reflect.Type]bool{}, fields)
	if len(fields) < 10 {
		t.Fatalf("only %d fields collected — reflection walk is broken", len(fields))
	}
	for f := range fields {
		if !strings.Contains(ts, f+":") && !strings.Contains(ts, f+"?:") {
			t.Errorf("api-types.ts missing wire field %q (add it, or json-tag it \"-\" if it must not ship)", f)
		}
	}
}

// TestWidgetPropsContract_GoFieldsPresentInTS pins top-level json tags on each
// widget prop struct against the matching Props interface in the widget source.
// Nested aggregate shapes are covered by TestAggregateContract_GoFieldsPresentInTS.
func TestWidgetPropsContract_GoFieldsPresentInTS(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		goType reflect.Type
		tsPath string
	}{
		{
			name:   "ActionPanelProps",
			goType: reflect.TypeOf(views.ActionPanelProps{}),
			tsPath: filepath.Join("..", "widgets", "action-panel", "ActionPanel.tsx"),
		},
		{
			name:   "LivePatchsetsProps",
			goType: reflect.TypeOf(views.LivePatchsetsProps{}),
			tsPath: filepath.Join("..", "widgets", "live-patchsets", "LivePatchsets.tsx"),
		},
		{
			name:   "ReviewSignalsProps",
			goType: reflect.TypeOf(views.ReviewSignalsProps{}),
			tsPath: filepath.Join("..", "widgets", "review-signals", "ReviewSignals.tsx"),
		},
		{
			name:   "DiffViewerProps",
			goType: reflect.TypeOf(views.DiffViewerProps{}),
			tsPath: filepath.Join("..", "widgets", "diff-viewer", "view.tsx"),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, err := os.ReadFile(c.tsPath)
			if err != nil {
				t.Fatalf("read %s: %v", c.tsPath, err)
			}
			ts := string(b)
			fields := map[string]bool{}
			// Walk only the top level: nested aggregate shapes are covered by
			// the aggregate contract test and parsed via api-types.ts imports.
			st := c.goType
			for i := 0; i < st.NumField(); i++ {
				tag := strings.Split(st.Field(i).Tag.Get("json"), ",")[0]
				if tag != "" && tag != "-" {
					fields[tag] = true
				}
			}
			for f := range fields {
				if !strings.Contains(ts, f+":") && !strings.Contains(ts, f+"?:") {
					t.Errorf("%s: %s missing prop field %q", c.name, c.tsPath, f)
				}
			}
		})
	}
}
