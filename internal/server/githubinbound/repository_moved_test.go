package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// A repository renamed or transferred on GitHub reaches the hook with the
// GitStack repo linked to it (by GitHub's id) and its name on GitHub now;
// other repository actions do not.
func TestReceiverDispatchesRepositoryMoved(t *testing.T) {
	resolve := func(_ context.Context, repoID, inst int64) (string, string, bool) {
		return "acme", "web", repoID == 77 && inst == 42
	}
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	var got []string
	r.WithRepositoryMoved(func(_ context.Context, ns, name, owner, repo string) error {
		got = append(got, ns+"/"+name+" -> "+owner+"/"+repo)
		return nil
	})
	for _, body := range []string{
		`{"action":"renamed","changes":{"repository":{"name":{"from":"web"}}},"repository":{"id":77,"full_name":"acme/web-archive"},"installation":{"id":42}}`,
		`{"action":"transferred","repository":{"id":77,"full_name":"acme-co/web-archive"},"installation":{"id":42}}`,
		`{"action":"archived","repository":{"id":77,"full_name":"acme/web"},"installation":{"id":42}}`,
		`{"action":"renamed","repository":{"id":99,"full_name":"other/web"},"installation":{"id":42}}`,
	} {
		if status, err := r.Handle(context.Background(), "repository", []byte(body), sign("topsecret", body)); err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
	}
	want := []string{"acme/web -> acme/web-archive", "acme/web -> acme-co/web-archive"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("hook got %v; want %v", got, want)
	}
}
