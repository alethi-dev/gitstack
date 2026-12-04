package gitcallbacks

import (
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
)

// A land finds its base branch's mirror push by the ids of the events it
// published, first in event order, and only once; another operation's
// tickets are not its own, and tickets nobody takes are dropped once they
// age past ticketHold.
func TestMirrorTicketsByEvent(t *testing.T) {
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	reg := NewMirrorTickets()
	reg.now = func() time.Time { return now }
	repair := &githubapp.PushTicket{Ref: "refs/heads/feat"}
	landMain := &githubapp.PushTicket{Ref: "refs/heads/main"}
	landFeat := &githubapp.PushTicket{Ref: "refs/heads/feat"}
	other := &githubapp.PushTicket{Ref: "refs/heads/main"}
	reg.add("E1", []*githubapp.PushTicket{repair})
	reg.add("E2", []*githubapp.PushTicket{landMain, landFeat})
	reg.add("E9", []*githubapp.PushTicket{other})

	if got := reg.Take([]string{"E1", "E2"}, "refs/heads/feat"); got != repair {
		t.Errorf("feat ticket = %p; want the first event's %p", got, repair)
	}
	if got := reg.Take([]string{"E1", "E2"}, "refs/heads/main"); got != nil {
		t.Errorf("second take = %p; want nothing, the events' tickets are taken once", got)
	}
	if got := reg.Take([]string{"E9"}, "refs/heads/main"); got != other {
		t.Errorf("other operation's ticket = %p; want %p", got, other)
	}

	reg.add("E3", []*githubapp.PushTicket{landMain})
	now = now.Add(ticketHold + time.Second)
	reg.add("E4", []*githubapp.PushTicket{landFeat})
	if got := reg.Take([]string{"E3"}, "refs/heads/main"); got != nil {
		t.Errorf("aged ticket = %p; want it dropped", got)
	}
	var none *MirrorTickets
	none.add("E5", []*githubapp.PushTicket{landMain})
	if got := none.Take([]string{"E5"}, "refs/heads/main"); got != nil {
		t.Errorf("nil registry kept %p", got)
	}
}
