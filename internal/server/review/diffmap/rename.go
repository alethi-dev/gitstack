package diffmap

import "github.com/alethi-dev/gitstack/internal/gitcmd"

// ParseRenames parses `git diff -M[--detect-copies] --name-status -z`
// output into an old-path → new-path map. Only R (rename) and C (copy)
// records contribute; A/M/D/U records are ignored. -z keeps the paths as
// they are: anchors key on the real path, which git would otherwise print
// C-quoted for a non-ASCII name.
func ParseRenames(out []byte) (map[string]string, error) {
	rows, err := gitcmd.ParseNameStatusZ(out)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, r := range rows {
		if r.OldPath != "" {
			m[r.OldPath] = r.Path
		}
	}
	return m, nil
}
