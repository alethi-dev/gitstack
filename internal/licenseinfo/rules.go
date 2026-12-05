package licenseinfo

// Rules is what a license lets people do, asks of them, and rules out,
// in the terms choosealicense.com uses.
type Rules struct {
	Name     string
	Permits  []string
	Requires []string
	Excludes []string
}

// The labels the rules table uses.
const (
	commercial  = "Commercial use"
	modify      = "Modification"
	distribute  = "Distribution"
	patentUse   = "Patent use"
	privateUse  = "Private use"
	notice      = "License and copyright notice"
	noticeSrc   = "License and copyright notice for source"
	stateChange = "State changes"
	discloseSrc = "Disclose source"
	networkUse  = "Network use is distribution"
	sameLicense = "Same license"
	sameFile    = "Same license (file)"
	sameLibrary = "Same license (library)"
	trademark   = "Trademark use"
	liability   = "Liability"
	warranty    = "Warranty"
)

var (
	permitsBasic  = []string{commercial, modify, distribute, privateUse}
	permitsPatent = []string{commercial, modify, distribute, patentUse, privateUse}
	noLiability   = []string{liability, warranty}
)

// rules is keyed by SPDX id, with the GNU licenses under their unsuffixed
// ids (tableKey).
var rules = map[string]Rules{
	"MIT": {
		Name: "MIT License", Permits: permitsBasic,
		Requires: []string{notice}, Excludes: noLiability,
	},
	"Apache-2.0": {
		Name: "Apache License 2.0", Permits: permitsPatent,
		Requires: []string{notice, stateChange}, Excludes: []string{trademark, liability, warranty},
	},
	"BSD-2-Clause": {
		Name: `BSD 2-Clause "Simplified" License`, Permits: permitsBasic,
		Requires: []string{notice}, Excludes: noLiability,
	},
	"BSD-3-Clause": {
		Name: `BSD 3-Clause "New" or "Revised" License`, Permits: permitsBasic,
		Requires: []string{notice}, Excludes: noLiability,
	},
	"ISC": {
		Name: "ISC License", Permits: permitsBasic,
		Requires: []string{notice}, Excludes: noLiability,
	},
	"MPL-2.0": {
		Name: "Mozilla Public License 2.0", Permits: permitsPatent,
		Requires: []string{discloseSrc, notice, sameFile}, Excludes: []string{trademark, liability, warranty},
	},
	"GPL-2.0": {
		Name: "GNU General Public License v2.0", Permits: permitsBasic,
		Requires: []string{discloseSrc, notice, sameLicense, stateChange}, Excludes: noLiability,
	},
	"GPL-3.0": {
		Name: "GNU General Public License v3.0", Permits: permitsPatent,
		Requires: []string{discloseSrc, notice, sameLicense, stateChange}, Excludes: noLiability,
	},
	"LGPL-2.1": {
		Name: "GNU Lesser General Public License v2.1", Permits: permitsBasic,
		Requires: []string{discloseSrc, notice, sameLibrary, stateChange}, Excludes: noLiability,
	},
	"LGPL-3.0": {
		Name: "GNU Lesser General Public License v3.0", Permits: permitsPatent,
		Requires: []string{discloseSrc, notice, sameLibrary, stateChange}, Excludes: noLiability,
	},
	"AGPL-3.0": {
		Name: "GNU Affero General Public License v3.0", Permits: permitsPatent,
		Requires: []string{discloseSrc, notice, networkUse, sameLicense, stateChange}, Excludes: noLiability,
	},
	"Unlicense": {
		Name: "The Unlicense", Permits: permitsBasic,
		Excludes: noLiability,
	},
	"CC0-1.0": {
		Name: "Creative Commons Zero v1.0 Universal", Permits: permitsBasic,
		Excludes: []string{trademark, patentUse, liability, warranty},
	},
	"BSL-1.0": {
		Name: "Boost Software License 1.0", Permits: permitsBasic,
		Requires: []string{noticeSrc}, Excludes: noLiability,
	},
	"EPL-2.0": {
		Name: "Eclipse Public License 2.0", Permits: permitsPatent,
		Requires: []string{discloseSrc, notice, sameLicense}, Excludes: noLiability,
	},
}

// Lookup returns the rules for an SPDX id as Identify reports it. ok is
// false for a license the table does not cover.
func Lookup(id string) (Rules, bool) {
	r, ok := rules[tableKey(id)]
	return r, ok
}
