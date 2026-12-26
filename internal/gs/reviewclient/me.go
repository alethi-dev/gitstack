package reviewclient

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// Me is the account a credential acts as.
type Me struct {
	ULID   string `json:"ulid"`
	Handle string `json:"handle"`
}

// TokenSelf is GET /api/v1/tokens/self: the scoped token a request
// carries and the user it acts as.
type TokenSelf struct {
	Token ScopedToken `json:"token"`
	User  Me          `json:"user"`
}

// Me is who the client's credential acts as: GET /me, or, for a scoped
// token, which may not call /me, the user GET /tokens/self names.
func (c *Client) Me(ctx context.Context) (Me, error) {
	if config.IsScopedToken(c.Cfg.Token) {
		var self TokenSelf
		if err := c.Do(ctx, "GET", "/tokens/self", nil, &self); err != nil {
			return Me{}, err
		}
		return self.User, nil
	}
	var me Me
	if err := c.Do(ctx, "GET", "/me", nil, &me); err != nil {
		return Me{}, err
	}
	return me, nil
}
