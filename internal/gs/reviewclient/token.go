package reviewclient

// ScopedToken is a scoped token's record (GET /api/v1/tokens/self,
// GET /api/v1/tokens). Times are RFC 3339 UTC; LastUsedAt is "" until the
// token is first used.
type ScopedToken struct {
	ID         string   `json:"id"`
	Token      string   `json:"token,omitempty"`
	Name       string   `json:"name"`
	Repo       string   `json:"repo"`
	RepoID     string   `json:"repo_id"`
	Scopes     []string `json:"scopes"`
	Branches   []string `json:"branches"`
	Agent      bool     `json:"agent"`
	CreatedAt  string   `json:"created_at"`
	ExpiresAt  string   `json:"expires_at"`
	Expired    bool     `json:"expired"`
	LastUsedAt string   `json:"last_used_at"`
	LastUsedIP string   `json:"last_used_ip"`
}
