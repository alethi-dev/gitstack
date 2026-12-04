package config

import (
	"net/url"
	"strings"
)

// NoreplyHost is the host of GitStack's noreply commit addresses
// (<handle>@users.noreply.<host>, users.NoreplyEmail): the public URL's
// host, lowercased, without its port, since an email domain has none.
// "localhost" when the URL has no host, or c is nil.
func (c *Config) NoreplyHost() string {
	if c == nil {
		return "localhost"
	}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Hostname() == "" {
		return "localhost"
	}
	return strings.ToLower(u.Hostname())
}
