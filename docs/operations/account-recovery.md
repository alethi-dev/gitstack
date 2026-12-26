# Account recovery

When someone has lost every way into their account (a lost passkey
device, a GitHub account they no longer control, a provider account that
is gone), they get back in one of two ways. Either they use one of their
own recovery codes, or the operator sends them a one-time recovery link.
Both sign them in to a session that can only add a new sign-in method.
The link's command also creates the first account of a new server. The
methods themselves are in [sign-in.md](sign-in.md).

## Recovery codes

Each account can hold one set of 10 recovery codes, such as
`7K2M-9QXD-4HTV-B3NP`. They are the person's own way back in, with no
operator involved, and the only one for an account that signs in with a
passkey alone: it has no email or GitHub identity an operator could check.

- **Getting a set.** A passkey signup shows a new set before anything
  else, with Copy, Download (a `.txt` file) and an "I saved these codes"
  box in front of Continue. Any account, GitHub ones included, gets a set
  from Settings, Sign-in methods, Recovery codes
  (`/settings/recovery-codes`). Generate needs a sign-in from the last 10
  minutes, as other sign-in changes do.
- **A set counts only once confirmed.** Nothing is stored until the box is
  ticked and Continue pressed. Someone who leaves the page has no set, and
  Settings says so. A new set from Settings replaces the old one at
  Continue: the old codes work until then, and stop the moment it is
  pressed, used or not.
- **Shown once.** A new set is shown to the browser that asked for it
  until Continue, then never again, and is dropped after 30 minutes
  unconfirmed. Only each code's SHA-256 hash is stored.
- **Using one.** "Use a recovery code" on the sign-in page
  (`/login/recovery-code`) asks for the handle and a code, in any case,
  with or without the dashes. A good code is spent and opens the same
  recovery session a link opens ([below](#what-the-person-sees)): adding a
  sign-in method finishes the recovery, signs out the account's other
  browsers, and revokes its `gs` devices and scoped tokens unless "Sign
  out every device and token" is unticked.
- **Wrong codes.** An unknown handle, a wrong code and a spent one get the
  same answer. Attempts are limited per client IP, and per handle from
  each IP ("Too many tries"), so no one can lock a handle out from
  elsewhere. A disabled account is refused, and its code is not spent.
- **Per process.** The new sets waiting for Continue and the attempt
  limits live in the server's memory: a restart, or another replica,
  loses a set waiting there, and the person generates a new one.
- **A code is not a sign-in method.** It never counts toward "the last
  method can't be removed", and a recovery that uses one still ends only
  when a method is added.
- **Settings warns** when two or fewer codes are left, or when an account
  that signs in only with passkeys has none. An account with no set and
  one sign-in method gets a quiet reminder there. Nothing nags elsewhere.
- **The admin user page** (`/admin/users/<handle>`) shows how many codes
  are left of the set and when it was made, never a code.
- **Audit rows:** `auth.recovery_codes_made` (with `signup`, or `replaced`
  and `replaced_left`), `auth.recovery_code_used` (`left`), and
  `auth.recovery_code_failed` (`handle`, `ip`, and a `reason` of
  `unknown_handle`, `wrong_code` or `account_disabled`), then
  `auth.recovery_complete` as for a link. A failure against an unknown
  handle has no target, and records the typed handle only when it could
  be one: anything else, a code typed in the wrong field included, is
  `(not a handle)`. `auth.recovery_codes_made` is written at Continue.

Someone with no codes left, or none saved, needs a recovery link.

## Recovery links

An operator mints a link when someone has no code to use.

### The operator rule

**Mint a link only after proving, by a channel you already trust, who is
asking.** The link is a full account takeover in the wrong hands. A
request that arrives by email or chat proves nothing by itself: confirm it
through something the account's owner already controls, such as the
GitHub identity the account is connected to, or a person or channel you
know. On gitstack.sh that means a request from the account's known GitHub
identity, or another channel the operator trusts.

Send the link over a channel only that person reads, and send it soon: it
lasts 10 minutes.

### Minting a link

Run the command where the server's environment is, since it opens the
app database (`GITSTACK_DATABASE_URL`) directly:

```sh
# in the container
docker exec -it gitstack gitstack-server admin login-link alice

# on Railway
railway ssh --service <service> --environment <environment> -- gitstack-server admin login-link alice
```

```
One-time link to @alice, valid until 15:04 UTC:
https://git.example.com/login/link#<token>
```

- The link goes to stdout alone, and the notes to stderr.
- **It works once, for 10 minutes.** Minting a new link for the account
  voids any earlier one that was never used. Only the token's hash is
  stored.
- The token is in the URL's fragment, which browsers never send, so it
  stays out of access logs and `Referer`.
- When `GITSTACK_PUBLIC_URL` is unset it prints the path,
  `/login/link#<token>`, to open on the server's own address.
- It refuses an unknown handle and a disabled account. Enable a disabled
  account first (`/admin/users/<handle>`, or `gsadmin user enable
  <handle>`).
- `--admin` makes the account a site admin, once the recovery completes.
- The mint is audited as `auth.login_link`, its use as
  `auth.login_link_used`, and the completion as `auth.recovery_complete`.

**On a server with no accounts** the command creates the account with that
handle first ("The server had no accounts: created @alice."), after the
handle checks signup makes. Use `--admin` for it: that is how a new server
gets its first admin when no one can sign up yet.

### What the person sees

1. The link opens a page with Continue. Continue signs them in to a
   recovery session. Link scanners that only fetch the page do nothing.
2. **The recovery session lasts 30 minutes** and is never renewed. It
   reaches only the recovery page, "Add a sign-in method": every other page
   sends the browser back there, the API and git answer 403
   `recovery_incomplete`, and a `gs login` cannot be approved from it.
3. On the recovery page they add a passkey, add GitHub sign-in, or add
   the OIDC provider, whichever the server offers and the account does not
   have yet.
4. **Adding a method new to the account completes the recovery.** The
   browser gets an ordinary session and lands on Settings, Sign-in
   methods; `--admin` applies; every other session of the account is
   signed out.
5. **"Sign out every device and token"** is ticked by default, and then
   the account's `gs` devices and scoped tokens are revoked too. Unticking
   it keeps them, for someone who lost a sign-in method but still trusts
   their machines.

A used or expired link shows "This link has expired or was already used.
Ask the server's operator for a new one."

### The command's warnings

The command warns, and still prints the link, when the recovery cannot
finish yet:

- **No method to add.** The server offers none of passkeys, GitHub or an
  OIDC provider (dev login does not count; an account cannot hold it). The
  recovery page of an admin, or of a link minted with `--admin`, then lists
  the settings that would give the server one; anyone else reads "Ask its
  admin to set one up." Set one up, restart the server, and reload the
  recovery page within its 30 minutes, or mint a new link.
- **Nothing left to add.** Passkeys are off, and the account already signs
  in with GitHub and the OIDC provider, whichever the server offers. The
  recovery page says the account has no sign-in method left to add. Turn
  passkeys on (a domain public URL, [sign-in.md](sign-in.md#methods)), or
  configure a method the account does not have.

## A server with no usable method

A server that offers no sign-in method refuses to start
(`no_sign_in_method`), so a recovery link cannot help: there is no server
to open it on. The refusal names the fixes:

- GitHub sign-in: `GITSTACK_GH_CLIENT_ID`, `GITSTACK_GH_CLIENT_SECRET`,
  `GITSTACK_GH_CALLBACK_URL`;
- an OIDC provider: `GITSTACK_OIDC_ISSUER`, `GITSTACK_OIDC_CLIENT_ID`
  ([oidc.md](oidc.md));
- passkeys: `GITSTACK_PUBLIC_URL` on https with a domain name, for example
  behind a proxy that gives the server a name and TLS;
- passkeys over an SSH tunnel: `GITSTACK_PUBLIC_URL=http://localhost:<port>`.

Set one, confirm with `gitstack-server check-config` that its `sign-in`
line lists a method, and restart. Then mint links for the accounts that
need one.
