package httpapi

import (
	"encoding/json"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/events"
)

// What a server keeps by a repo's name, it forgets when the repo is
// renamed (docs/design/2026-12-01-repo-rename.md, "In-memory state keyed by
// name"). The mirror queue and its pending markers, the auto-revert
// watcher's slots and the CI dispatch keys are keyed by the repo's id, so
// a rename leaves them as they are. What is left is the storage counter's
// cached sizes, which a repo created at the old name would otherwise read
// for up to their 30 seconds. Every server hears the rename on
// events.ReposTopic, its own included.

// watchRenames forgets, on every rename any server publishes, the state
// this server keeps by the old name, until the server shuts down.
func (s *Server) watchRenames() {
	if s.bus == nil {
		return
	}
	sub := s.bus.Subscribe(events.ReposTopic)
	go func() {
		defer sub.Close()
		for {
			select {
			case <-s.shutdown:
				return
			case ev, ok := <-sub.Ch():
				if !ok {
					return
				}
				if ev.Name != events.RepoRenamedEvent {
					continue
				}
				var r events.RepoRenamed
				if err := json.Unmarshal(ev.Payload, &r); err != nil {
					log.Warn("repo renamed: bad payload", "err", err)
					continue
				}
				s.forgetRepoName(r.Namespace, r.From)
			}
		}
	}()
}

// forgetRepoName drops what this server keeps under the repo name ns/name
// that a rename gave up: the cached size, and with it its namespace's
// total, so the next check measures again.
func (s *Server) forgetRepoName(ns, name string) {
	s.storageCounter().Invalidate(ns, name)
}

// publishRepoRenamed tells every server, this one included, that the repo
// id was renamed in ns from one name to another.
func (s *Server) publishRepoRenamed(id, ns, from, to string) {
	if s.bus == nil {
		s.forgetRepoName(ns, from)
		return
	}
	body, err := json.Marshal(events.RepoRenamed{ID: id, Namespace: ns, From: from, To: to})
	if err != nil {
		return
	}
	s.bus.Publish(events.Event{Name: events.RepoRenamedEvent, Payload: body}, events.ReposTopic)
}
