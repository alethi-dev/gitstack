package gitcmd

import "strings"

// AlternatesEnv is the GIT_ALTERNATE_OBJECT_DIRECTORIES entry naming
// dirs, for a command that reads their objects as alternates. git splits
// the value on ':' unless an entry is a double-quoted C-style string, so
// every entry is quoted: a path holding ':', '"' or '\' stays one entry.
func AlternatesEnv(dirs ...string) string {
	quoted := make([]string, len(dirs))
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	for i, d := range dirs {
		quoted[i] = `"` + esc.Replace(d) + `"`
	}
	return "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strings.Join(quoted, ":")
}
