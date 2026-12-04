package server

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The audit log as the admin console words it: one sentence per row,
// "@grindlemire made @ops an admin", for the Overview's Admin actions and
// the Server page's audit log. Every action the server writes
// (adminstate.AuditWriter's callers: the admin web, the API gsadmin
// drives, sign-ins, billing and the CI connectors) has its wording here;
// an action this file does not know reads as its raw name.

// adminAuditSignIn reports whether action is a sign-in event rather than
// an admin change: the auth.* rows and gs device approvals. The Overview's
// Admin actions leave them out; the audit log's filter splits on it.
func adminAuditSignIn(action string) bool {
	return strings.HasPrefix(action, "auth.") || strings.HasPrefix(action, "cli_login.")
}

// adminAuditAdminAction reports whether action is a change an admin
// made: not a sign-in, and not a CI connector's own work (integration.*),
// which runs on its own. The Overview's Admin actions and the audit log's
// Admin actions filter list only these.
func adminAuditAdminAction(action string) bool {
	return !adminAuditSignIn(action) && !strings.HasPrefix(action, "integration.")
}

// adminAuditRows turns entries into the rows the views show, timed
// against now.
func adminAuditRows(entries []adminstate.AuditEntry, now time.Time) []views.AdminAuditRow {
	out := make([]views.AdminAuditRow, 0, len(entries))
	for _, e := range entries {
		row := views.AdminAuditRow{
			ID:     e.ID,
			Action: e.Action,
			Actor:  adminAuditActor(e.Actor),
			Says:   adminAuditSays(e),
			Target: strings.TrimSpace(e.TargetType + " " + e.TargetID),
			SignIn: adminAuditSignIn(e.Action),
		}
		if at := e.At(); !at.IsZero() {
			row.When = adminhealth.FormatAgo(at, now)
			row.At = at.UTC().Format("2006-01-02 15:04 UTC")
		}
		out = append(out, row)
	}
	return out
}

// adminAuditActor is who did it: a handle, or the server's own jobs by
// name. ListAudit leaves an actor it cannot resolve as its id.
func adminAuditActor(actor string) views.AdminAuditPart {
	switch actor {
	case "":
		return views.AdminAuditPart{Text: "GitStack", Em: true}
	case "stripe-sweeper":
		return views.AdminAuditPart{Text: "The billing sweep", Em: true}
	case "seat-sync":
		return views.AdminAuditPart{Text: "The seat sync", Em: true}
	case "github-org-sync":
		return views.AdminAuditPart{Text: "The GitHub org sync", Em: true}
	case refs.AutorevertULID:
		return views.AdminAuditPart{Text: "Auto-revert", Em: true}
	}
	return views.AdminAuditPart{Text: "@" + actor, Em: true}
}

// adminAuditSays is the rest of the sentence after the actor: what they
// did, to what.
func adminAuditSays(e adminstate.AuditEntry) []views.AdminAuditPart {
	a := e.ArgValues()
	arg := func(k string) string {
		switch v := a[k].(type) {
		case string:
			return v
		case float64:
			return fmt.Sprintf("%g", v)
		case bool:
			return fmt.Sprint(v)
		}
		return ""
	}
	t := func(s string) views.AdminAuditPart { return views.AdminAuditPart{Text: s} }
	em := func(s string) views.AdminAuditPart { return views.AdminAuditPart{Text: s, Em: true} }
	mono := func(s string) views.AdminAuditPart { return views.AdminAuditPart{Text: s, Em: true, Mono: true} }
	at := func(h string) views.AdminAuditPart { return em("@" + h) }
	// repo is the repo an entry names: its target, or its "repo" arg for
	// the rows that target the repo by id or a review.
	repo := func() views.AdminAuditPart {
		if e.TargetType == "repo" && strings.Contains(e.TargetID, "/") {
			return em(e.TargetID)
		}
		if r := arg("repo"); strings.Contains(r, "/") {
			return em(r)
		}
		return em(e.TargetID)
	}
	target := e.TargetID

	switch e.Action {
	// Users.
	case "user.patch":
		return adminAuditUserPatch(a, target)
	case "user.logout":
		if a["kept_session"] == true {
			return []views.AdminAuditPart{t("signed "), at(target), t(" out everywhere else")}
		}
		return []views.AdminAuditPart{t("signed "), at(target), t(" out everywhere")}
	case "user.delete":
		return []views.AdminAuditPart{t("deleted "), at(target)}
	case "user.create":
		if a["is_admin"] == true {
			return []views.AdminAuditPart{t("created "), at(target), t(" as a site admin")}
		}
		return []views.AdminAuditPart{t("created "), at(target)}

	// Feedback.
	case "feedback.respond":
		return []views.AdminAuditPart{t("responded to feedback "), mono(target)}
	case "feedback.resolve", "feedback.reopen", "feedback.archive", "feedback.restore", "feedback.delete":
		verb := map[string]string{
			"feedback.resolve": "resolved", "feedback.reopen": "reopened", "feedback.archive": "archived",
			"feedback.restore": "restored", "feedback.delete": "deleted",
		}[e.Action]
		return []views.AdminAuditPart{t(verb + " feedback "), mono(target)}

	// Orgs.
	case "org.member.add":
		out := []views.AdminAuditPart{t("added "), at(arg("handle")), t(" to "), em(target)}
		if r := arg("role"); r != "" {
			out = append(out, t(" as "+adminAuditArticle(r)+" "+r))
		}
		return out
	case "org.member.set_role":
		return []views.AdminAuditPart{t("made "), at(arg("handle")), t(" " + adminAuditArticle(arg("role")) + " " + arg("role") + " of "), em(target)}
	case "org.member.remove":
		return []views.AdminAuditPart{t("removed "), at(arg("handle")), t(" from "), em(target)}
	case "org.member.leave":
		return []views.AdminAuditPart{t("left "), em(target)}
	case "org.member.github_remove":
		why := ", who left the GitHub org"
		if arg("reason") == "not_admin" {
			why = ", who is no longer an admin of the GitHub org"
		}
		return []views.AdminAuditPart{t("removed "), at(arg("handle")), t(" from "), em(target), t(why)}

	// Repos.
	case "repo.grant":
		return []views.AdminAuditPart{t("gave "), at(arg("user")), t(" " + arg("role") + " access to "), repo()}
	case "repo.revoke":
		return []views.AdminAuditPart{t("removed "), at(arg("user")), t(" from "), repo()}
	case "repo.delete":
		return []views.AdminAuditPart{t("deleted "), repo()}
	case "repo.visibility":
		return []views.AdminAuditPart{t("made "), repo(), t(" " + arg("visibility"))}
	case "repo.pull":
		return []views.AdminAuditPart{t("pulled GitHub into "), repo()}
	case "repo.resync":
		return []views.AdminAuditPart{t("resynced "), repo(), t(" to GitHub")}
	case "repo.github_link.set":
		return []views.AdminAuditPart{t("linked "), repo(), t(" to GitHub")}
	case "repo.github_mirror.create":
		return []views.AdminAuditPart{t("mirrored "), repo(), t(" to GitHub")}
	case "repo.github_mirror.remove":
		return []views.AdminAuditPart{t("removed the GitHub mirror of "), repo()}
	case "repo.mirror_retry":
		return []views.AdminAuditPart{t("retried the GitHub mirror of "), repo()}
	case "repo.prune_merged":
		return []views.AdminAuditPart{t("pruned landed branches in "), repo()}
	case "repo.prune_invalid_reviews":
		return []views.AdminAuditPart{t("pruned invalid reviews in "), repo()}
	case "repo.skip_push":
		return []views.AdminAuditPart{t("skipped a stuck push in "), repo()}
	case "repo.remeasure":
		return []views.AdminAuditPart{t("remeasured "), repo()}
	case "repo.restore_main":
		out := []views.AdminAuditPart{t("restored the default branch of "), repo()}
		if sha := arg("sha"); sha != "" {
			out = append(out, t(" to "), mono(adminShortSHA(sha)))
		}
		return out
	case "repo.policy.propose":
		return []views.AdminAuditPart{t("proposed a landing policy for "), repo()}
	case "repo.vouch.propose":
		return []views.AdminAuditPart{t("proposed vouch settings for "), repo()}

	// Reviews.
	case "review.checks_override":
		return []views.AdminAuditPart{t("landed "), mono(target), t(" in "), repo(), t(" past its checks")}
	case "review.summaries_fixed":
		return []views.AdminAuditPart{t("fixed the review summaries")}
	case "autorevert.land":
		return []views.AdminAuditPart{t("reverted "), mono(target), t(" in "), repo()}

	// Plans and billing.
	case "plan.set":
		return []views.AdminAuditPart{t("put "), em(target), t(" on " + planTierLabel(arg("tier")))}
	case "plan.clear":
		return []views.AdminAuditPart{t("cleared the plan of "), em(target)}
	case "plan.grace_expired":
		return []views.AdminAuditPart{t("ended the grace period of "), em(target)}
	case "billing.reconcile":
		return []views.AdminAuditPart{t("reconciled billing with Stripe")}
	case "billing.seats_synced":
		out := []views.AdminAuditPart{t("synced the seats of "), em(target)}
		if from, to := arg("from"), arg("to"); from != "" && to != "" {
			out = append(out, t(" from "), mono(from), t(" to "), mono(to))
		}
		return out

	// Storage and the server.
	case "storage.maintain":
		return []views.AdminAuditPart{t("ran storage maintenance")}
	case "storage.pause_deletes":
		return []views.AdminAuditPart{t("paused storage deletes")}
	case "storage.resume_deletes":
		return []views.AdminAuditPart{t("resumed storage deletes")}
	case "storage.bind":
		return []views.AdminAuditPart{t("bound the storage")}
	case "storage.bind.adopt":
		return []views.AdminAuditPart{t("adopted the storage binding")}
	case "server_settings_set":
		return []views.AdminAuditPart{t("changed " + adminAuditSettings(a["settings"]))}
	case "settings.forget_github":
		return []views.AdminAuditPart{t("removed the GitHub App")}
	case "demo.reseed":
		return []views.AdminAuditPart{t("reseeded the demo")}
	case "activity.backfill":
		return []views.AdminAuditPart{t("backfilled activity")}
	case "activity.commits":
		return []views.AdminAuditPart{t("backfilled commit activity for "), repo()}

	// CI connectors.
	case "integration.connect":
		return []views.AdminAuditPart{t("connected " + adminAuditCIName(arg("kind")) + " to "), repo()}
	case "integration.disconnect":
		return []views.AdminAuditPart{t("disconnected " + adminAuditCIName(arg("kind")) + " from "), repo()}
	case "integration.fetch_token":
		return []views.AdminAuditPart{t("made a CI fetch token for "), repo()}
	case "integration.webhook_secret":
		return []views.AdminAuditPart{t("made a CI webhook secret for "), repo()}
	case "integration.creator_not_admin":
		what := "a CI token"
		if arg("credential") == "signing_secret" {
			what = "a CI signing secret"
		}
		return []views.AdminAuditPart{t("refused " + what + " for "), repo(), t(": its creator no longer administers it")}
	case "integration.comment":
		return []views.AdminAuditPart{t("commented on "), mono(target), t(" in "), repo()}
	case "integration.push":
		return []views.AdminAuditPart{t("pushed to "), repo()}

	// Sign-ins.
	case "cli_login.approve":
		return []views.AdminAuditPart{t("signed in to gs")}
	case "cli_login.deny":
		return []views.AdminAuditPart{t("turned down a gs sign-in")}
	case "auth.setup_admin":
		return []views.AdminAuditPart{t("set up the server as its first admin")}
	case "auth.login_link":
		if h := arg("handle"); h != "" {
			return []views.AdminAuditPart{t("made a sign-in link for "), at(h)}
		}
		return []views.AdminAuditPart{t("made a sign-in link")}
	case "auth.login_link_used":
		return []views.AdminAuditPart{t("signed in with a sign-in link")}
	case "auth.method_add":
		return []views.AdminAuditPart{t("added a " + adminAuditMethod(arg("method")) + " sign-in")}
	case "auth.method_remove":
		return []views.AdminAuditPart{t("removed a " + adminAuditMethod(arg("method")) + " sign-in")}
	case "auth.reauth":
		return []views.AdminAuditPart{t("confirmed it was them")}
	case "auth.reauth_wrong_account":
		return []views.AdminAuditPart{t("confirmed with another account")}
	case "auth.recovery_codes_made":
		return []views.AdminAuditPart{t("made recovery codes")}
	case "auth.recovery_code_used":
		return []views.AdminAuditPart{t("signed in with a recovery code")}
	case "auth.recovery_code_failed":
		return []views.AdminAuditPart{t("entered a wrong recovery code")}
	case "auth.recovery_complete":
		return []views.AdminAuditPart{t("recovered their account")}
	case "auth.passkey_locked":
		return []views.AdminAuditPart{t("had a passkey locked")}
	case "auth.commit_email":
		return []views.AdminAuditPart{t("changed their commit email")}
	case "auth.contact_email":
		return []views.AdminAuditPart{t("changed their contact email")}
	case "auth.oidc_issuer_rewrite":
		return []views.AdminAuditPart{t("moved OIDC sign-ins to "), mono(target)}
	}
	out := []views.AdminAuditPart{mono(e.Action)}
	if tg := strings.TrimSpace(e.TargetType + " " + target); tg != "" {
		out = append(out, t(" on "), em(tg))
	}
	return out
}

// adminAuditUserPatch words a user.patch: each change it made, joined.
func adminAuditUserPatch(a map[string]any, handle string) []views.AdminAuditPart {
	who := views.AdminAuditPart{Text: "@" + handle, Em: true}
	t := func(s string) views.AdminAuditPart { return views.AdminAuditPart{Text: s} }
	var out []views.AdminAuditPart
	add := func(parts ...views.AdminAuditPart) {
		if len(out) > 0 {
			out = append(out, t(" and "))
		}
		out = append(out, parts...)
	}
	switch a["is_admin"] {
	case true:
		add(t("made "), who, t(" an admin"))
	case false:
		add(t("removed "), who, t(" as an admin"))
	}
	switch a["disabled"] {
	case true:
		add(t("disabled "), who)
	case false:
		add(t("enabled "), who)
	}
	if q, ok := a["invite_quota"].(float64); ok {
		add(t("set the invite quota of "), who, t(" to "), views.AdminAuditPart{Text: fmt.Sprintf("%g", q), Em: true, Mono: true})
	}
	if len(out) == 0 {
		return []views.AdminAuditPart{t("changed "), who}
	}
	return out
}

// adminAuditSettings names the server settings a server_settings_set
// changed, in the words of the Server page.
func adminAuditSettings(v any) string {
	list, _ := v.([]any)
	seen := map[string]bool{}
	var names []string
	for _, n := range list {
		s, _ := n.(string)
		name := s
		switch {
		case s == "signup_mode":
			name = "who can sign up"
		case s == "usage_ping":
			name = "the usage ping"
		case s == "private_trial":
			name = "the private repo trial"
		case strings.HasPrefix(s, "gh_app_"):
			name = "the GitHub App"
		}
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "the server settings"
	}
	sort.Strings(names)
	return strings.Join(names, " and ")
}

// adminAuditMethod names a sign-in method.
func adminAuditMethod(m string) string {
	switch m {
	case "github":
		return "GitHub"
	case "passkey":
		return "passkey"
	case "oidc":
		return "single sign-on"
	case "":
		return "new"
	}
	return m
}

// adminAuditCIName names a CI connector's kind.
func adminAuditCIName(kind string) string {
	switch kind {
	case "buildkite":
		return "Buildkite"
	case "webhook":
		return "a CI webhook"
	case "":
		return "CI"
	}
	return kind
}

// adminAuditArticle is "an" before a vowel sound, else "a".
func adminAuditArticle(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an"
	}
	return "a"
}

// adminShortSHA is a commit id cut to its first seven characters.
func adminShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
