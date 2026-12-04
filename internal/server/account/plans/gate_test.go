package plans

import "testing"

// TestUpgradeURL pins the exact strings every upgrade link on the product is
// built from. Two independent surfaces (httpapi's 402 detail and the SSR repo
// settings refusal) used to build these by hand, so the format is asserted
// here rather than left to whichever caller is read first.
func TestUpgradeURL(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ns      string
		feature Feature
		want    string
	}{
		{"bare", "", "", "/buy"},
		{"namespace only", "acme", "", "/buy?ns=acme"},
		{"reason only", "", FeatureRepoLimit, "/buy?reason=repo_limit"},
		{"both", "acme", FeaturePrivateCollaborators, "/buy?ns=acme&reason=private_collaborators"},
		{"namespace needs escaping", "a b", FeaturePrivateTrial, "/buy?ns=a+b&reason=private_trial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := UpgradeURL(tc.ns, tc.feature); got != tc.want {
				t.Errorf("UpgradeURL(%q, %q) = %q; want %q", tc.ns, tc.feature, got, tc.want)
			}
		})
	}
}

// TestParseFeature pins that only the known vocabulary round-trips: the
// values arrive from a query param, so anything else must degrade to the zero
// Feature rather than flow onward as a string.
func TestParseFeature(t *testing.T) {
	for _, f := range []Feature{
		FeatureRepoLimit, FeaturePrivateCollaborators, FeatureNamespaceWritable, FeaturePrivateTrial,
	} {
		got, ok := ParseFeature(string(f))
		if !ok || got != f {
			t.Errorf("ParseFeature(%q) = %q, %v; want %q, true", f, got, ok, f)
		}
	}
	for _, junk := range []string{
		"", "member_cap", "REPO_LIMIT", "repo_limit ", `<script>alert(1)</script>`,
		"repo_limit&ns=victim", "../../etc/passwd",
	} {
		if got, ok := ParseFeature(junk); ok || got != "" {
			t.Errorf("ParseFeature(%q) = %q, %v; want \"\", false", junk, got, ok)
		}
	}
}

// Members are the only thing pricing sells; repos and storage are fair use.
func TestFeatureFairUse(t *testing.T) {
	for f, want := range map[Feature]bool{
		FeatureRepoLimit:            true,
		FeatureNamespaceWritable:    true,
		FeaturePrivateCollaborators: false,
	} {
		if got := f.FairUse(); got != want {
			t.Errorf("%s.FairUse() = %v; want %v", f, got, want)
		}
	}
}
