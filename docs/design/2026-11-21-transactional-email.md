# Transactional email

Status: built (2026-11-21).

GitStack sends one email today: the invite (`internal/server/email`). This
adds the mail an account needs to stay safe and paid for: a notice when its
sign-in changes, and a warning before an unpaid org goes read-only. Stripe
already sends receipts and failed-payment mail, so we send none of those.

## Where a user's mail goes

Each user has at most one **contact email**, the address every notice goes
to. It is one of their verified addresses (`user_emails`):

- The one they chose in Settings, Account, Contact email
  (`user_contact_emails`), while it is still a verified address of theirs.
- Otherwise the account email GitHub gave us (`users.email`), when it is
  verified.
- Otherwise their first verified address.

Noreply addresses (`@users.noreply.github.com`, GitStack's own) never
receive mail, so they are never a contact email. A user with no address
gets no mail. Nothing else changes for them.

Passkey sign-up collects no email, so Settings lets anyone add one:

1. They type an address. We email it a link that expires in 30 minutes.
   The token is 32 random bytes; we store only its SHA-256
   (`email_confirmations`).
2. The link opens a page that asks them to confirm. It needs them signed in
   as the account that asked, and it confirms on a POST, so a mail scanner
   that follows links confirms nothing and someone else's click cannot add
   their address to this account.
3. Confirming spends the token (one statement, so only once), adds the
   address as a verified `user_emails` row with source `confirmed`, and
   makes it the contact email.

Limits: 5 links an hour per user, 5 a day per address across all users, so
nobody can use GitStack to flood an inbox. An address another user holds is
refused at the confirm step, never at the request, so the form does not
tell anyone whose address it is. A confirmed address counts like a GitHub one
for commit matching; a later GitHub sign-in that lists it leaves its source
alone.

## What we send

| Event | Who gets it | Where it is triggered |
|---|---|---|
| Passkey added / removed | the user | `httpapi/passkeys.go`, `ui/server/handlers_settings_signin.go` |
| GitHub or OIDC sign-in connected / removed | the user | `httpapi/github_link.go`, `github_app.go`, `oidc_signin.go`, the same Settings remove |
| Recovery code used to sign in | the user | `httpapi/recovery_codes.go` |
| New recovery codes made (not at sign-up) | the user | `ui/server/handlers_recovery_codes.go` |
| Contact email changed | the old address and the new one | Settings, Account |
| Account deleted | the user | `httpapi/admin_mutate_users.go` |
| Payment failed, grace started | the org's owners and admins, or the personal account | billing sweep |
| Three days before read-only | same | billing sweep |
| Now read-only | same | billing sweep |

Every security notice says what happened, when, and what to do if it was
not them. The time is in the user's own time zone (`users.time_zone`, the
one their contribution chart uses), 12-hour with the zone's abbreviation
("9:03 AM EST", or "UTC+3" for a zone with none), or in UTC when they set
none. The account-deleted notice reads the zone before the delete, as it
does the address. Its button opens the Settings page, which needs a
sign-in and does nothing by itself; the only other link is the server's
home page under the card. None carries a secret. The old address learns only a
masked form of the new one (`j***@example.com`), since the old mailbox may
belong to someone else by now.

The account-deleted notice reads the contact email before the delete and is
sent after the delete succeeds, so a failed delete sends nothing.

## How they look

Every email, the invite included, shares one frame (`email/notice.go`):
light by default, since many clients force or ignore dark styles, with the
console's dark look under `prefers-color-scheme: dark` for the clients that
honor it (Apple Mail). The mark is an 80px PNG
(`/assets/brand/gitstack-mark-80.png`, served by every server) shown at
40px, since email clients do not render SVG. Under the card: "GitStack ·
Source control built for agents" and a link to the server.

`GITSTACK_SUPPORT_EMAIL` names a help address ("If you didn't expect this,
email support@alethi.dev."); without it the line sends the reader to the
people who run the server. It is also the Reply-To unless
`GITSTACK_EMAIL_REPLY_TO` sets another, so gitstack.sh sets only the
support address.

## Sending exactly once

A deploy runs two servers at once, so neither "remember we sent it" in
memory nor a plain loop on each server works. Every notice goes through
one table, `email_outbox`:

1. **Enqueue.** The code that saw the event writes a row with the rendered
   message and a unique `key`. The insert is `ON CONFLICT (key) DO NOTHING`,
   so a second enqueue of the same notice is a no-op. Security notices get
   a fresh random key (the request that made the change runs once). Grace
   notices are keyed by subscription, grace deadline, stage and recipient
   (`grace:<sub>:<deadline>:<stage>:<user>`): the deadline is set once per
   grace period and never moves (`SetGrace` only sets it when none is
   running), so each stage goes to each person once per period, however
   many sweeps see it.
2. **Claim.** One cluster job, `email-outbox`, drains the table every 30
   seconds and right after an enqueue on its own server. It claims a row
   with `UPDATE ... WHERE id = (SELECT ... FOR UPDATE SKIP LOCKED)`, which
   flips it from `pending` to `sending`. Two drainers (a lease handover
   during a deploy) can never claim the same row.
3. **Send.** Resend gets the row's key as its `Idempotency-Key`, so a retry
   of the same row within 24 hours is one email at Resend's end too.
4. **Record.** `sent` on success. A transient failure goes back to
   `pending` with a later `next_at`; a 4xx or the fifth attempt is
   `failed`. A row left in `sending` for 10 minutes (the server died
   mid-send) goes back to `pending` and is retried under the same key.

Old rows are scrubbed, not deleted: after 30 days the address and bodies are
cleared and the key stays, so a grace notice can never be sent twice
because its row was cleaned up.

With no `GITSTACK_RESEND_API_KEY` the client logs each email instead of
sending it (as for invites), and the row is marked `sent`, so the sandbox
shows every notice in the server log.

## The grace sweep

The billing sweep (`billing-grace-sweep`, every 10 minutes, already a
cluster job) also looks at every live subscription in grace:

- Grace running and more than 3 days left: the "grace started" notice.
- 3 days or less left: the reminder.
- Grace over and the namespace demoted to free (or already free): the
  read-only notice.

It sends only the stage the subscription is in now. A server that was down
when grace started sends the reminder, not a late "grace started" next to
it. A manually managed (comped) plan never goes read-only, so it gets none
of these.

## Not in this stack

- Mail for anything that is not security or billing (reviews, mentions).
- Letting a user turn security notices off. They are the kind of mail an
  account owner needs most when someone else is in the account.
