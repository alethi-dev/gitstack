package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/server/usageping"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The admin console's server page (views.AdminServerPage): the settings
// an admin changes in the app, stored in Postgres beside the env
// variables that set them (docs/design/2026-11-11-setup-wizard.md).

// GitHubManifestFlow is where Connect GitHub sends the manifest and trades
// GitHub's code for the App: github.com and its API, or the sandbox's
// stand-in for GitHub (fakegithub).
type GitHubManifestFlow struct {
	// WebBase is GitHub's site, where the browser posts the manifest.
	WebBase string
	// APIBase is GitHub's API, which converts the code.
	APIBase string
	// Client makes the conversion call; nil is http.DefaultClient.
	Client *http.Client
	// Off is why the server cannot connect GitHub this way ("" when it
	// can): its public URL is not one GitHub could reach.
	Off string
	// EnvApp is set when env configures the App (GITSTACK_GH_APP_*):
	// the page shows it read only.
	EnvApp bool
}

// adminServerPaths.
const (
	adminServerPath         = "/admin/server"
	adminServerCallbackPath = "/admin/server/github/callback"
)

// githubOrgPattern is a GitHub organization login.
var githubOrgPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

func (s *Server) registerAdminServerRoutes(r chi.Router) {
	r.Get(adminServerPath, s.page(s.handleAdminServer))
	r.Post(adminServerPath+"/signup", s.handleAdminServerSignup)
	r.Post(adminServerPath+"/trial", s.handleAdminServerTrial)
	r.Post(adminServerPath+"/homepage", s.handleAdminServerHomepage)
	r.Post(adminServerPath+"/usage", s.handleAdminServerUsage)
	r.Post(adminServerPath+"/github/start", s.handleAdminServerGitHubStart)
	r.Get(adminServerCallbackPath, s.page(s.handleAdminServerGitHubCallback))
	r.Post(adminServerPath+"/github/confirm", s.handleAdminServerGitHubConfirm)
	r.Post(adminServerPath+"/github/disconnect", s.handleAdminServerGitHubDisconnect)
}

func (s *Server) handleAdminServer(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.opts.ServerSettings == nil {
		s.renderNotFound(w, r)
		return
	}
	d := s.adminServerData(r)
	if s.opts.TrialAvailable {
		d.Trial = &views.AdminServerTrial{On: s.opts.ServerSettings.PrivateTrialOn()}
	}
	if s.opts.Hosted {
		d.Homepage = &views.AdminServerHomepage{Shown: s.opts.ServerSettings.HomepageShown()}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminServerPage(s.adminPageHeader(r, csrf), d).Render(r.Context(), w)
}

// adminServerData is the server page's sections and its Server internals,
// the Client IP section read off r.
func (s *Server) adminServerData(r *http.Request) views.AdminServerData {
	ctx := r.Context()
	return views.AdminServerData{
		Signup:    s.adminServerSignup(),
		GitHub:    s.adminServerGitHub(),
		Ping:      s.adminServerPing(ctx),
		ClientIP:  adminServerClientIP(r, clientip.Current()),
		Audit:     s.adminServerAudit(ctx, r.URL.Query().Get("audit"), time.Now()),
		Internals: s.adminServerInternals(ctx),
	}
}

// The audit log's filter: admin changes (the default,
// adminAuditAdminAction), sign-ins, or every row.
const (
	adminAuditAdmin   = "admin"
	adminAuditSignIns = "signins"
	adminAuditAll     = "all"
)

// adminAuditShown and adminAuditRead are how many rows the audit log
// lists, and how many of the newest it reads so each filter can fill that.
const (
	adminAuditShown = 50
	adminAuditRead  = 200
)

// adminServerAudit is the Server page's audit log under filter: the newest
// rows it keeps, at most adminAuditShown, and each filter's count of the
// rows it would list. nil without the provider or when the read fails.
func (s *Server) adminServerAudit(ctx context.Context, filter string, now time.Time) *views.AdminServerAudit {
	if s.opts.AdminAudit == nil {
		return nil
	}
	entries, err := s.opts.AdminAudit(ctx, adminAuditRead)
	if err != nil {
		log.ErrorContext(ctx, "admin server: audit", "err", err)
		return nil
	}
	if filter != adminAuditSignIns && filter != adminAuditAll {
		filter = adminAuditAdmin
	}
	keep := map[string][]adminstate.AuditEntry{}
	for _, e := range entries {
		for _, f := range []string{adminAuditAll, adminAuditSignIns, adminAuditAdmin} {
			if f == adminAuditSignIns && !adminAuditSignIn(e.Action) || f == adminAuditAdmin && !adminAuditAdminAction(e.Action) {
				continue
			}
			if len(keep[f]) < adminAuditShown {
				keep[f] = append(keep[f], e)
			}
		}
	}
	seg := func(key, label string) views.AdminSegment {
		u := adminServerPath + "?audit=" + key + "#audit"
		if key == adminAuditAdmin {
			u = adminServerPath + "#audit"
		}
		return views.AdminSegment{Key: key, Label: label, Count: len(keep[key]), URL: u, Selected: key == filter}
	}
	return &views.AdminServerAudit{
		Filter: []views.AdminSegment{
			seg(adminAuditAdmin, "Admin actions"),
			seg(adminAuditSignIns, "Sign-ins"),
			seg(adminAuditAll, "All"),
		},
		Rows: adminAuditRows(keep[filter], now),
	}
}

// adminServerInternals is the Server internals disclosure, from the cached
// health snapshot plus the cheap in-process reads (runtime, feedback, org
// seats). A failed user read is logged and counts no users.
func (s *Server) adminServerInternals(ctx context.Context) views.AdminServerInternals {
	snap := s.adminHealth.Get(ctx)
	allUsers, err := s.opts.Users.All(ctx)
	if err != nil {
		log.ErrorContext(ctx, "admin server: list users", "err", err)
	}
	in := views.AdminServerInternals{
		Runtime:       adminRuntimeStats(snap.Facts.Process),
		Application:   adminApplicationStats(allUsers, s.opts.Feedback.List(ctx)),
		Organizations: s.adminOrgSeatStats(ctx),
	}
	if st := snap.Facts.Status; st != nil {
		in.Application = append(in.Application, views.AdminStat{Label: "db size", Value: adminBytes(st.DBSizeBytes)})
	}
	if b := snap.Facts.Billing; b != nil {
		for _, pd := range b.PastDue {
			in.PastDue = append(in.PastDue, views.AdminStat{Label: pd.Namespace, Value: "grace ends " + pd.GraceEnds.UTC().Format("Jan 2, 2006")})
		}
	}
	return in
}

// adminRuntimeStats is the Server internals runtime block.
func adminRuntimeStats(p adminhealth.Process) []views.AdminStat {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	revision, buildTime, modified := buildVCSInfo()
	if revision == "unknown" {
		revision, modified = p.Revision, ""
	}
	return []views.AdminStat{
		{Label: "build", Value: buildinfo.Version},
		{Label: "go version", Value: runtime.Version()},
		{Label: "platform", Value: runtime.GOOS + "/" + runtime.GOARCH},
		{Label: "build revision", Value: revision + modified},
		{Label: "build time", Value: buildTime},
		{Label: "uptime", Value: adminhealth.FormatUptime(time.Since(processStart))},
		{Label: "goroutines", Value: strconv.Itoa(runtime.NumGoroutine())},
		{Label: "cpus", Value: strconv.Itoa(runtime.NumCPU())},
		{Label: "heap in use", Value: adminhealth.FormatBytes(ms.HeapInuse)},
		{Label: "heap allocated (cum)", Value: adminhealth.FormatBytes(ms.TotalAlloc)},
		{Label: "memory from OS", Value: adminhealth.FormatBytes(ms.Sys)},
		{Label: "gc runs", Value: strconv.Itoa(int(ms.NumGC))},
		{Label: "last gc pause", Value: time.Duration(ms.PauseNs[(ms.NumGC+255)%256]).String()},
	}
}

// adminApplicationStats is the Server internals application block: admin
// and feedback counts that no longer earn a place on the board itself.
func adminApplicationStats(allUsers []users.User, items []feedback.Item) []views.AdminStat {
	admins := 0
	for _, u := range allUsers {
		if u.IsAdmin {
			admins++
		}
	}
	features, bugs, votes := 0, 0, 0
	for _, item := range items {
		votes += item.VoteCount()
		if item.Kind == feedback.KindBug {
			bugs++
		} else {
			features++
		}
	}
	return []views.AdminStat{
		{Label: "admins", Value: strconv.Itoa(admins)},
		{Label: "feature requests", Value: strconv.Itoa(features)},
		{Label: "bug reports", Value: strconv.Itoa(bugs)},
		{Label: "feedback upvotes", Value: strconv.Itoa(votes)},
	}
}

func (s *Server) adminServerSignup() views.AdminServerSignup {
	v, src := s.opts.ServerSettings.Get(settings.SignupMode)
	d := views.AdminServerSignup{Mode: v}
	if src == settings.Env {
		d.Env = "GITSTACK_SIGNUP_MODE"
	}
	if d.Mode == "" {
		d.Mode = "closed"
	}
	if d.Mode == "open" && s.opts.PasskeySignupOpen {
		d.Warning = "GITSTACK_PASSKEY_SIGNUP is on, so anyone can make an account with only a passkey."
	}
	return d
}

func (s *Server) adminServerGitHub() views.AdminServerGitHub {
	st := s.opts.ServerSettings
	d := views.AdminServerGitHub{Env: s.opts.GitHubManifest.EnvApp, Off: s.opts.GitHubManifest.Off}
	if !d.Env && st.HasStoredGitHubApp() {
		d.Stored = true
		d.Name, d.Slug = st.Value(settings.GitHubAppName), st.Value(settings.GitHubAppSlug)
		d.AppURL = st.Value(settings.GitHubAppURL)
		d.Owner, d.OwnerURL = st.Value(settings.GitHubAppOwner), st.Value(settings.GitHubAppOwnerURL)
	}
	return d
}

func (s *Server) adminServerPing(ctx context.Context) views.AdminServerPing {
	v, src := s.opts.ServerSettings.Get(settings.UsagePing)
	d := views.AdminServerPing{On: usageping.Enabled(v), URL: s.opts.UsagePingURL}
	if src == settings.Env {
		d.Env = "GITSTACK_USAGE_PING"
	}
	if s.opts.UsagePayload != nil {
		p, err := s.opts.UsagePayload(ctx)
		if err != nil {
			log.ErrorContext(ctx, "usage ping payload", "err", err)
		}
		d.Payload = p
	}
	return d
}

// adminServerWrite stores values as the admin, answering 404 to anyone
// else; ok reports whether it stored them.
func (s *Server) adminServerWrite(w http.ResponseWriter, r *http.Request, values map[settings.Name]string) bool {
	user, _, _ := s.currentUser(r)
	if user == nil || !user.IsAdmin || s.opts.ServerSettings == nil {
		s.renderNotFound(w, r)
		return false
	}
	if err := s.opts.ServerSettings.Set(r.Context(), values, user.ULID); err != nil {
		if errors.Is(err, settings.ErrSetByEnv) {
			http.Error(w, "set by its env variable", http.StatusConflict)
			return false
		}
		s.serverError(w, r, "admin server settings", err)
		return false
	}
	names := make([]string, 0, len(values))
	for n := range values {
		names = append(names, string(n))
	}
	if s.opts.Audit != nil {
		s.opts.Audit(r.Context(), user.ULID, "server_settings_set", "server", "settings", map[string]any{"settings": names})
	}
	return true
}

func (s *Server) handleAdminServerSignup(w http.ResponseWriter, r *http.Request) {
	mode := r.PostFormValue("mode")
	if mode != "closed" && mode != "open" {
		http.Error(w, "mode is closed or open", http.StatusBadRequest)
		return
	}
	if !s.adminServerWrite(w, r, map[settings.Name]string{settings.SignupMode: mode}) {
		return
	}
	d := s.adminServerSignup()
	d.Saved = true
	writeNavFragment(w, r, views.AdminServerSignupSection(d))
}

// handleAdminServerTrial turns the hosted trial of private repos on or
// off. It takes effect at once: every trial check reads the setting
// (billing.Resolver.WithTrials).
func (s *Server) handleAdminServerTrial(w http.ResponseWriter, r *http.Request) {
	if !s.opts.TrialAvailable {
		s.renderNotFound(w, r)
		return
	}
	v := r.PostFormValue("trial")
	if v != "on" && v != "off" {
		http.Error(w, "trial is on or off", http.StatusBadRequest)
		return
	}
	if !s.adminServerWrite(w, r, map[settings.Name]string{settings.PrivateTrial: v}) {
		return
	}
	writeNavFragment(w, r, views.AdminServerTrialSection(views.AdminServerTrial{On: s.opts.ServerSettings.PrivateTrialOn(), Saved: true}))
}

// handleAdminServerHomepage picks the homepage visitors get. It takes
// effect at once: handleHomePage reads the setting on every request.
func (s *Server) handleAdminServerHomepage(w http.ResponseWriter, r *http.Request) {
	if !s.opts.Hosted {
		s.renderNotFound(w, r)
		return
	}
	page := r.PostFormValue("homepage")
	if page != settings.HomepageOriginal && page != settings.HomepageFactory {
		http.Error(w, "homepage is original or factory", http.StatusBadRequest)
		return
	}
	if !s.adminServerWrite(w, r, map[settings.Name]string{settings.Homepage: page}) {
		return
	}
	writeNavFragment(w, r, views.AdminServerHomepageSection(views.AdminServerHomepage{Shown: s.opts.ServerSettings.HomepageShown(), Saved: true}))
}

func (s *Server) handleAdminServerUsage(w http.ResponseWriter, r *http.Request) {
	v := "off"
	if r.PostFormValue("on") == "on" {
		v = "on"
	}
	if !s.adminServerWrite(w, r, map[settings.Name]string{settings.UsagePing: v}) {
		return
	}
	d := s.adminServerPing(r.Context())
	d.Saved = true
	writeNavFragment(w, r, views.AdminServerPingSection(d))
}

// manifestPending is a Connect GitHub between the admin's Create and their
// Use this App: bound to the admin's session, held in memory for an hour.
type manifestPending struct {
	session string
	created time.Time
	app     *githubapp.ManifestApp
}

// manifestPendingTTL bounds a Connect GitHub; GitHub's code is good for an
// hour too.
const manifestPendingTTL = time.Hour

type manifestStates struct {
	mu sync.Mutex
	m  map[string]manifestPending
}

func (m *manifestStates) put(state string, p manifestPending) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m == nil {
		m.m = map[string]manifestPending{}
	}
	for k, v := range m.m {
		if time.Since(v.created) > manifestPendingTTL {
			delete(m.m, k)
		}
	}
	m.m[state] = p
}

// get is the pending Connect GitHub for state, if session started it and
// it is not stale.
func (m *manifestStates) get(state, session string) (manifestPending, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.m[state]
	if !ok || p.session != session || time.Since(p.created) > manifestPendingTTL {
		return manifestPending{}, false
	}
	return p, true
}

func (m *manifestStates) drop(state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.m, state)
}

// manifestSessionKey binds a pending step to the admin's session without keeping
// the session's token: its CSRF token's hash.
func manifestSessionKey(csrf string) string {
	h := sha256.Sum256([]byte("manifest\x00" + csrf))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (s *Server) handleAdminServerGitHubStart(w http.ResponseWriter, r *http.Request) {
	user, csrf, _ := s.currentUser(r)
	if user == nil || !user.IsAdmin || s.opts.ServerSettings == nil || s.opts.GitHubManifest.Off != "" || s.opts.GitHubManifest.EnvApp {
		s.renderNotFound(w, r)
		return
	}
	// owner is "me" (the admin's own account) or "org" (the organization
	// typed in org). A form without owner names the org by org alone.
	org := strings.TrimSpace(r.PostFormValue("org"))
	switch r.PostFormValue("owner") {
	case "me":
		org = ""
	case "org":
		if org == "" {
			s.adminServerGitHubFormError(w, r, org, "Enter the organization's name on GitHub.")
			return
		}
	}
	if org != "" && !githubOrgPattern.MatchString(org) {
		s.adminServerGitHubFormError(w, r, org, "That isn't a GitHub organization name.")
		return
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		s.serverError(w, r, "manifest state", err)
		return
	}
	state := base64.RawURLEncoding.EncodeToString(buf)
	s.ghManifests.put(state, manifestPending{session: manifestSessionKey(csrf), created: time.Now()})
	m := githubapp.NewManifest(githubapp.ManifestName(s.opts.PublicURL), s.opts.PublicURL, adminServerCallbackPath)
	d := s.adminServerGitHub()
	d.Pending = &views.AdminServerGitHubCreate{
		Action: githubapp.NewAppURL(s.opts.GitHubManifest.WebBase, org, state), Manifest: m.JSON(), Owner: org,
	}
	writeNavFragment(w, r, views.AdminServerGitHubSection(d))
}

// adminServerGitHubFormError answers a Continue on GitHub whose owner is
// wrong with the section again, the field marked.
func (s *Server) adminServerGitHubFormError(w http.ResponseWriter, r *http.Request, org, msg string) {
	d := s.adminServerGitHub()
	d.Org, d.OrgError = org, msg
	writeNavFragment(w, r, views.AdminServerGitHubSection(d))
}

func (s *Server) handleAdminServerGitHubCallback(w http.ResponseWriter, r *http.Request) {
	_, csrf, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	p, found := s.ghManifests.get(state, manifestSessionKey(csrf))
	if !found || code == "" || s.opts.ServerSettings == nil {
		s.renderNotFound(w, r)
		return
	}
	app, err := githubapp.ConvertManifest(r.Context(), s.opts.GitHubManifest.Client, s.opts.GitHubManifest.APIBase, code)
	if err != nil {
		log.ErrorContext(r.Context(), "github manifest conversion", "err", err)
		d := s.adminServerData(r)
		d.GitHub.Error = "GitHub did not hand over the App. Try Continue on GitHub again."
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_ = views.AdminServerPage(s.adminPageHeader(r, csrf), d).Render(r.Context(), w)
		return
	}
	p.app = &app
	s.ghManifests.put(state, p)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.AdminServerGitHubConfirmPage(s.adminPageHeader(r, csrf), views.AdminServerGitHubConfirm{
		State: state, Name: app.Name, Slug: app.Slug, AppURL: app.HTMLURL, Owner: app.Owner.Login, OwnerURL: app.Owner.HTMLURL,
	}).Render(r.Context(), w)
}

func (s *Server) handleAdminServerGitHubConfirm(w http.ResponseWriter, r *http.Request) {
	user, csrf, _ := s.currentUser(r)
	if user == nil || !user.IsAdmin {
		s.renderNotFound(w, r)
		return
	}
	state := r.PostFormValue("state")
	p, found := s.ghManifests.get(state, manifestSessionKey(csrf))
	if !found || p.app == nil {
		s.renderNotFound(w, r)
		return
	}
	app := p.app
	if !s.adminServerWrite(w, r, map[settings.Name]string{
		settings.GitHubAppID: strconv.FormatInt(app.ID, 10), settings.GitHubAppSlug: app.Slug,
		settings.GitHubAppClientID: app.ClientID, settings.GitHubAppClientSecret: app.ClientSecret,
		settings.GitHubAppPrivateKey: app.PEM, settings.GitHubAppWebhookSecret: app.WebhookSecret,
		settings.GitHubAppName: app.Name, settings.GitHubAppURL: app.HTMLURL,
		settings.GitHubAppOwner: app.Owner.Login, settings.GitHubAppOwnerURL: app.Owner.HTMLURL,
	}) {
		return
	}
	s.ghManifests.drop(state)
	w.Header().Set("HX-Redirect", adminServerPath+"#github")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminServerGitHubDisconnect(w http.ResponseWriter, r *http.Request) {
	values := map[settings.Name]string{}
	for _, n := range settings.GitHubAppSettings {
		values[n] = ""
	}
	if !s.adminServerWrite(w, r, values) {
		return
	}
	writeNavFragment(w, r, views.AdminServerGitHubSection(s.adminServerGitHub()))
}
