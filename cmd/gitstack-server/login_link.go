package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The recovery login link (docs/design/2026-11-01-sign-in.md, "Recovery
// login link"): an operator mints a one-time link to a user's account for
// someone who cannot sign in, after proving out of band who is asking. The
// link signs in to a session that reaches only the recovery page until the
// user adds a sign-in method.

// loginLinkPath is the page the link opens. The token rides in the
// fragment, which browsers never send.
const loginLinkPath = "/login/link"

// adminCommand is `gitstack-server admin`: operator actions on the app
// database, run beside the server.
func adminCommand() *cli.Command {
	return &cli.Command{
		Name:  "admin",
		Usage: "Operator actions on accounts",
		Commands: []*cli.Command{
			{
				Name: "login-link",
				Usage: "Print a one-time recovery link to an account, valid for 10 minutes. " +
					"Mint one only after proving out of band who is asking: the link is the account",
				ArgsUsage: "<handle>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "admin", Usage: "make the account a site admin once the recovery completes"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() != 1 {
						return errors.New("name one account: admin login-link <handle>")
					}
					rt, err := config.LoadRuntime()
					if err != nil {
						return fmt.Errorf("runtime config: %w", err)
					}
					return loginLinkAction(ctx, rt.Config, rt.Token, c.Args().First(), c.Bool("admin"), os.Stdout, os.Stderr)
				},
			},
		},
	}
}

// loginLinkAction mints a recovery link to handle's account and prints it
// to out, with what the operator should know first on notes. On a server
// with no users it creates the account with that handle, after the
// handle checks signup makes. admin applies only when the recovery
// completes. The mint is audited as auth.login_link. secretKey opens the
// stored settings, for a GitHub App connected in Admin > Server.
func loginLinkAction(ctx context.Context, cfg *config.Config, secretKey, handle string, admin bool, out, notes io.Writer) error {
	handle = signup.NormalizeHandle(handle)
	sqlDB, err := openAppDB(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer sqlDB.Close()
	us := users.NewPostgresStore(sqlDB)

	created := false
	u, found := us.ByHandle(ctx, handle)
	if !found {
		n, err := db.New(sqlDB).CountUsers(ctx)
		if err != nil {
			return fmt.Errorf("count users: %w", err)
		}
		if n > 0 {
			return fmt.Errorf("no account @%s", handle)
		}
		if u, err = createFirstAccount(ctx, us, handle); err != nil {
			return err
		}
		created = true
		fmt.Fprintf(notes, "The server had no accounts: created @%s.\n", handle)
	}
	if u.Disabled {
		return fmt.Errorf("@%s is disabled; enable the account before sending it a recovery link", u.Handle)
	}

	token, expires, err := loginlinks.NewStore(sqlDB).Mint(ctx, u.ULID, admin)
	if err != nil {
		return err
	}
	if err := adminstate.NewAuditWriter(sqlDB).Write(ctx, adminstate.AuditRecord{
		Action: "auth.login_link", TargetType: "user", TargetID: u.ULID,
		Args: map[string]any{
			"handle": u.Handle, "admin": admin, "created": created,
			"expires_at": expires.UTC().Format(time.RFC3339),
		},
	}); err != nil {
		return err
	}

	stored := false
	if cfg.GitHubOAuth.ClientID == "" {
		st, err := loadSettings(ctx, sqlDB, secretKey)
		if err == nil {
			stored, err = storedGitHubSignIn(cfg, st)
		}
		if err != nil {
			fmt.Fprintf(notes, "warning: the stored settings could not be read, so a GitHub App connected in Admin > Server is not counted below: %v\n", err)
		}
	}
	m := signInMethodsFor(cfg, stored)
	if w := loginLinkWarning(m); w != "" {
		fmt.Fprintln(notes, w)
	} else {
		ids, err := us.Identities(ctx, u.ULID)
		if err != nil {
			return fmt.Errorf("read @%s's sign-in methods: %w", u.Handle, err)
		}
		if w := nothingLeftWarning(cfg, m, u.Handle, ids); w != "" {
			fmt.Fprintln(notes, w)
		}
	}
	link := loginLinkPath + "#" + token
	if cfg.CanonicalPublicURL == "" {
		fmt.Fprintln(notes, "GITSTACK_PUBLIC_URL is not set: open this path on the server's own address.")
	} else {
		link = cfg.CanonicalPublicURL + link
	}
	fmt.Fprintf(notes, "One-time link to @%s, valid until %s:\n", u.Handle, expires.Local().Format("15:04 MST"))
	_, err = fmt.Fprintln(out, link)
	return err
}

// createFirstAccount makes the first account of an empty server, with the
// handle checks signup makes: the handle rules and the site's reserved
// names. It has no sign-in method; the recovery adds its first.
func createFirstAccount(ctx context.Context, us users.Store, handle string) (*users.User, error) {
	switch signup.ValidateHandle(handle) {
	case signup.HandleReserved:
		return nil, fmt.Errorf("@%s is one of the site's reserved names; pick another handle", handle)
	case signup.HandleInvalid:
		return nil, fmt.Errorf("%q is not a valid handle: use lowercase letters, digits and single hyphens, up to 39 characters", handle)
	}
	id, err := ulid.New()
	if err != nil {
		return nil, err
	}
	u := users.User{ULID: id, Handle: handle, DisplayName: handle, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := us.Add(ctx, u); err != nil {
		return nil, fmt.Errorf("create @%s: %w", handle, err)
	}
	return &u, nil
}

// recoveryMethods is the methods a recovery can add: passkeys, GitHub and
// the OIDC provider. Dev login is not one, since an account cannot hold it.
var recoveryMethods = []string{methods.Passkey, methods.GitHub, methods.OIDC}

// loginLinkWarning is what the operator should know before handing a link
// to a server whose methods m hold none a recovery can add, "" otherwise:
// the link's session would reach only the recovery page, which for an
// admin lists the settings that give the server one.
func loginLinkWarning(m signInMethods) string {
	if slices.ContainsFunc(m.Names, func(n string) bool { return slices.Contains(recoveryMethods, n) }) {
		return ""
	}
	return "warning: this server has no sign-in method the account can add (passkeys, GitHub or an OIDC provider), " +
		"so the recovery cannot finish yet. The link's session reaches only the recovery page, " +
		"which for an admin (or a link minted with --admin) lists the settings that give the server one. " +
		"Set one and restart the server, then add it on that page."
}

// nothingLeftWarning is what the operator should know when the server
// offers methods m but none the account can still add, "" otherwise: with
// passkeys off, an account that already signs in with GitHub and the OIDC
// provider the server offers has nothing left to link, so its recovery
// cannot finish. The command warns rather than refuses: the operator may
// be about to turn passkeys on.
func nothingLeftWarning(cfg *config.Config, m signInMethods, handle string, ids []users.Identity) string {
	if slices.Contains(m.Names, methods.Passkey) {
		return ""
	}
	issuer, _ := oidc.NormalizeIssuer(cfg.OIDC.Issuer)
	held := func(method string) bool {
		return slices.ContainsFunc(ids, func(id users.Identity) bool {
			return id.Method == method && (method != methods.OIDC || id.Provider == issuer)
		})
	}
	offered := 0
	for _, name := range m.Names {
		if name != methods.GitHub && name != methods.OIDC {
			continue
		}
		offered++
		if !held(name) {
			return ""
		}
	}
	if offered == 0 {
		return ""
	}
	return "warning: @" + handle + " already signs in with every method this server offers that an account can link " +
		"(GitHub, the OIDC provider), and passkeys are off, so the recovery cannot finish: " +
		"the recovery page will have nothing to add. Turn on passkeys or another method first."
}
