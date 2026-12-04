package httpapi

import (
	"context"
	"sort"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// ReservedNamespaceHolders names the repos (ns/name) and accounts (@handle)
// that sit in a namespace the server now keeps for its own routes
// (registry.IsReservedNamespace): rows from before the name was reserved.
// They are not served on the web or over git until renamed, so the server
// logs them at boot and Admin > Overview names them. A failed users read
// leaves the accounts out; the repos are still named.
func (s *Server) ReservedNamespaceHolders(ctx context.Context) []string {
	var out []string
	for _, r := range s.repos.List(ctx) {
		if registry.IsReservedNamespace(r.Namespace) {
			out = append(out, r.QualifiedName())
		}
	}
	var handles []string
	if all, err := s.users.All(ctx); err == nil {
		for _, u := range all {
			if registry.IsReservedNamespace(u.Handle) {
				handles = append(handles, "@"+u.Handle)
			}
		}
	}
	if s.orgNamespaces != nil {
		for _, o := range s.orgNamespaces.All(ctx) {
			if registry.IsReservedNamespace(o.Handle) {
				handles = append(handles, "@"+o.Handle)
			}
		}
	}
	sort.Strings(out)
	sort.Strings(handles)
	return append(out, handles...)
}
