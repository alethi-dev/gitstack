package server

import (
	"sort"

	"github.com/alethi-dev/gitstack/ui/views"
)

// sortCollaborators orders rows owner, write, read and then by handle.
func sortCollaborators(rows []views.RepoSettingsCollaborator) {
	sort.Slice(rows, func(i, j int) bool {
		if ri, rj := collabRoleRank(rows[i].Role), collabRoleRank(rows[j].Role); ri != rj {
			return ri < rj
		}
		return rows[i].Handle < rows[j].Handle
	})
}
