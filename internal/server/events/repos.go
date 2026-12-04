package events

// ReposTopic carries the server-wide repo events: every server subscribes
// to it, and the bridge brings it every other server's, so each process
// drops the state it keeps by a repo's name when the name changes.
const ReposTopic = "repos"

// RepoRenamedEvent is the event a rename publishes on ReposTopic, with a
// RepoRenamed payload.
const RepoRenamedEvent = "repo.renamed"

// RepoRenamed is RepoRenamedEvent's payload: the repo's id, its namespace,
// and its name before and after.
type RepoRenamed struct {
	ID        string `json:"id"`
	Namespace string `json:"namespace"`
	From      string `json:"from"`
	To        string `json:"to"`
}
