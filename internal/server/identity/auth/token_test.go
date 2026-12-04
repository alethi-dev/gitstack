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
