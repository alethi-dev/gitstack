package gitcmd

import "strings"

// fsckDowngrades lists the fsck message ids that are downgraded from error to
// warning on every transfer the server verifies. Under transfer fsck git runs
// index-pack --strict, which promotes every default-warning message to an
// error, so without this list a fetch or push carrying old but harmless
// history would be refused outright. Each entry is format-history noise that
// git itself reads without complaint and that no client can be exploited
// through; none of the path-safety checks (hasDotgit, gitmodulesSymlink,
// treeNotSorted, duplicateEntries, and friends) appear here on purpose.
//
// The ids must be spelled as git 2.39 knows them: fetch-pack and receive-pack
// skip an unknown id with a warning, so a typo silently loses the downgrade.
// TestNetworkFetchFsckBehavioral proves each one against the local git: a
// fetch through Command must not print "unknown msg id" for any of them.
var fsckDowngrades = []string{
	// Trees written by pre-1.0 git carry "040000" directory modes with a
	// leading zero. Very common in imports of old projects; git parses the
	// mode identically.
	"zeroPaddedFilemode",
	// Ident-line (author/committer/tagger) format checks. cvs2git, git-svn,
	// and pre-1.0 git produced lines with odd timezones ("-0", "+051800"),
	// unparsable dates, a missing "<email>", or a "<" in the name. The
	// ident line is display metadata only: nothing on a client trusts it
	// for paths, commands, or config.
	"badTimezone",
	"badDate",
	"badEmail",
	"badName",
	"missingEmail",
	"missingNameBeforeEmail",
	"missingSpaceBeforeDate",
	"missingSpaceBeforeEmail",
	// Tree entries pointing at the all-zero object id, left behind by old
	// git-svn and gitk bugs. A blob or tree entry at the null oid can never
	// arrive here: the sending pack-objects dies on it before fsck runs.
	// The only shape this downgrade admits is a gitlink (submodule) entry
	// at the null oid, which fsck walks past as a non-object and which no
	// client ever tries to read.
	"nullSha1",
	// Tag objects from pre-1.5 git have no tagger line, and some carry a
	// name that fails today's refname rules. Both are informational in
	// git fsck already; listed so a future change to the fsck defaults
	// cannot start refusing decades-old release tags.
	"badTagName",
	"missingTaggerEntry",
}

// FetchFsckConfig returns the -c global options that make a fetch or clone
// verify every received object (fetch.fsckObjects) with the historical
// downgrades applied. Command adds it to every Network invocation.
func FetchFsckConfig() []string { return fsckConfig("fetch") }

// ReceiveFsckConfig returns the -c global options that make receive-pack
// verify every pushed object (receive.fsckObjects) with the historical
// downgrades applied. The smart-HTTP push path adds it to receive-pack.
func ReceiveFsckConfig() []string { return fsckConfig("receive") }

// LocalFsckConfig returns the -c global options that give a plain git
// fsck the transfer downgrades, so checking objects the server already
// stores judges them as their push or fetch was judged (the storage
// core's daily full integrity check).
func LocalFsckConfig() []string {
	out := make([]string, 0, 2*len(fsckDowngrades))
	for _, id := range fsckDowngrades {
		out = append(out, "-c", "fsck."+id+"=warn")
	}
	return out
}

// fsckConfig builds the option list for one transfer direction. git does not
// fall back from fetch.fsck.<msg> or receive.fsck.<msg> to fsck.<msg>, so the
// downgrades are emitted under the direction-specific key.
func fsckConfig(direction string) []string {
	out := make([]string, 0, 2*(len(fsckDowngrades)+1))
	out = append(out, "-c", direction+".fsckObjects=true")
	for _, id := range fsckDowngrades {
		out = append(out, "-c", direction+".fsck."+id+"=warn")
	}
	return out
}

// ReceiveStrictArg is the --strict option receive-pack hands index-pack
// when receive.fsckObjects is on with ReceiveFsckConfig's downgrades, for
// a server that checks objects it wrote itself as a push's would be
// checked (an API commit).
func ReceiveStrictArg() string {
	parts := make([]string, len(fsckDowngrades))
	for i, id := range fsckDowngrades {
		parts[i] = strings.ToLower(id) + "=warn"
	}
	return "--strict=" + strings.Join(parts, ",")
}
