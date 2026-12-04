package vouch

import (
	"context"
	"database/sql"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/db"
	trustdown "github.com/alethi-dev/gitstack/internal/vouch"
)

// DBAccounts finds the accounts entries name in the app database.
type DBAccounts struct{ q *db.Queries }

// NewAccounts reads accounts from sqlDB (the read pool).
func NewAccounts(sqlDB *sql.DB) DBAccounts { return DBAccounts{q: db.New(sqlDB)} }

// ByNames implements Accounts with one query, whatever the count.
func (a DBAccounts) ByNames(ctx context.Context, logins, handles []string) ([]Account, error) {
	if len(logins) == 0 && len(handles) == 0 {
		return nil, nil
	}
	rows, err := a.q.GetVouchAccounts(ctx, db.GetVouchAccountsParams{Logins: lowered(logins), Handles: lowered(handles)})
	if err != nil {
		return nil, err
	}
	out := make([]Account, 0, len(rows))
	for _, r := range rows {
		out = append(out, Account{ULID: r.ULID, Handle: r.Handle, GitHubID: r.GitHubID, GitHubLogin: r.GitHubLogin, AvatarURL: r.GitHubAvatarURL})
	}
	return out, nil
}

func lowered(ss []string) db.TextList {
	out := make(db.TextList, 0, len(ss))
	for _, s := range ss {
		out = append(out, strings.ToLower(s))
	}
	return out
}

// Match is the account an entry names, if exactly one: a GitHub login (an
// entry with no platform, or github:) or this server's handle
// (<platform>:<handle>). A login two accounts hold names neither.
type Match struct {
	Line    trustdown.Line
	Account *Account
}

// Resolve matches each entry of lines to its account with one lookup.
// An entry on another platform, or one naming no account, has none.
func (g *Gate) Resolve(ctx context.Context, lines []trustdown.Line) ([]Match, error) {
	entries := trustdown.Entries(lines)
	var logins, handles []string
	for _, e := range entries {
		switch {
		case !e.HasPlatform || e.Platform == trustdown.DefaultPlatform:
			logins = append(logins, e.Username)
		case e.Platform == g.platform:
			handles = append(handles, e.Username)
		}
	}
	var found []Account
	if g.cfg.Accounts != nil {
		var err error
		if found, err = g.cfg.Accounts.ByNames(ctx, logins, handles); err != nil {
			return nil, err
		}
	}
	byLogin, byHandle := map[string][]int{}, map[string]int{}
	for i, a := range found {
		if a.GitHubLogin != "" {
			l := strings.ToLower(a.GitHubLogin)
			byLogin[l] = append(byLogin[l], i)
		}
		byHandle[strings.ToLower(a.Handle)] = i
	}
	out := make([]Match, 0, len(entries))
	for _, e := range entries {
		m := Match{Line: e}
		switch {
		case !e.HasPlatform || e.Platform == trustdown.DefaultPlatform:
			if ids := byLogin[e.Username]; len(ids) == 1 {
				m.Account = &found[ids[0]]
			}
		case e.Platform == g.platform:
			if i, ok := byHandle[e.Username]; ok {
				m.Account = &found[i]
			}
		}
		out = append(out, m)
	}
	return out, nil
}
