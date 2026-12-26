package auth

import "testing"

func TestNewTokenIsURLSafeAndUnique(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("tokens collided")
	}
	if len(a) < 32 {
		t.Errorf("token too short: %d", len(a))
	}
	for _, c := range a {
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-' || c == '_':
		default:
			t.Errorf("non-URL-safe char in token: %q", c)
		}
	}
}

// A device token never starts with a prefix the auth middleware reads as
// another kind of token: one that does is drawn again.
func TestNewDeviceTokenAvoidsReservedPrefixes(t *testing.T) {
	draws := []string{"gst_scoped", "gsi_integration", "plain"}
	drawToken = func() (string, error) {
		tok := draws[0]
		draws = draws[1:]
		return tok, nil
	}
	t.Cleanup(func() { drawToken = NewToken })
	if tok, err := NewDeviceToken(); err != nil || tok != "plain" {
		t.Fatalf("NewDeviceToken = %q, %v; want the first draw with no reserved prefix", tok, err)
	}
}
