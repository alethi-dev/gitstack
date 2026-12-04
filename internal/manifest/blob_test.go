package manifest

import (
	"reflect"
	"testing"
)

func TestUnmarshalBlobRoundTripsMarshalBlob(t *testing.T) {
	orig := &Manifest{
		Branch:    "feat-a",
		BranchTip: "1111111111111111111111111111111111111111",
		Reviews: []ManifestRow{
			{ReviewID: "R1", TipSHA: "2222222222222222222222222222222222222222"},
			// Validate requires the last review tip to equal branch_tip.
			{ReviewID: "R2", TipSHA: "1111111111111111111111111111111111111111"},
		},
	}
	blob, err := MarshalBlob(orig)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	got, err := UnmarshalBlob(blob)
	if err != nil {
		t.Fatalf("UnmarshalBlob: %v", err)
	}
	if !reflect.DeepEqual(orig, got) {
		t.Fatalf("round-trip mismatch:\n orig=%+v\n got =%+v", orig, got)
	}
	blob2, err := MarshalBlob(got)
	if err != nil {
		t.Fatalf("MarshalBlob(got): %v", err)
	}
	if string(blob2) != string(blob) {
		t.Fatalf("re-marshal bytes differ:\n%s\n---\n%s", blob, blob2)
	}
}

func TestMarshalPersistentDropsTransientFields(t *testing.T) {
	m := &Manifest{
		Branch:    "feat-a",
		BranchTip: "1111111111111111111111111111111111111111",
		Reviews: []ManifestRow{
			{ReviewID: "R1", TipSHA: "1111111111111111111111111111111111111111"},
		},
		Resolves: []string{"01KX8GE1G25VSXBTZP21R68WF9"},
	}
	got, err := MarshalPersistent(m)
	if err != nil {
		t.Fatalf("MarshalPersistent: %v", err)
	}
	bare := *m
	bare.Resolves = nil
	want, err := MarshalBlob(&bare)
	if err != nil {
		t.Fatalf("MarshalBlob: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("MarshalPersistent =\n%s\nwant\n%s", got, want)
	}
	if len(m.Resolves) != 1 {
		t.Errorf("input mutated: resolves = %v", m.Resolves)
	}
}

func TestUnmarshalBlobRejectsUnknownField(t *testing.T) {
	if _, err := UnmarshalBlob([]byte(`{"branch":"x","reviews":[],"bogus":1}`)); err == nil {
		t.Fatal("want error on unknown field, got nil")
	}
}
