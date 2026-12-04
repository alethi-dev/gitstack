package fakegithub

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The GitHub App manifest flow (docs/design/2026-11-11-setup-wizard.md,
// "Connect GitHub"): GitHub's new-app page, which takes a manifest and
// sends the browser back to its redirect_url with a code, and the
// conversion that trades the code for the App. The stand-in makes an App
// on the page's Create, owned by octo-dev or the organization in the path,
// with a real private key, so the server can install it as it would
// GitHub's.

// manifestApp is an App the stand-in made from a manifest, until its code
// is converted.
type manifestApp struct {
	id                  int64
	name, owner         string
	clientID, secret    string
	webhookSecret, pemS string
}

// manifestFields are the parts of a manifest the stand-in reads.
type manifestFields struct {
	Name        string `json:"name"`
	RedirectURL string `json:"redirect_url"`
	Hook        struct {
		URL string `json:"url"`
	} `json:"hook_attributes"`
}

// ManifestWebBase is where the browser posts a manifest: GitHub's
// https://github.com, as a path on the server.
func (g *GitHub) ManifestWebBase() string { return Path }

// ManifestAPIBase is the conversion's API base, answered by Transport.
func (g *GitHub) ManifestAPIBase() string { return apiHost + Path + "/api" }

func (g *GitHub) registerManifest() {
	g.mux.HandleFunc("POST "+Path+"/settings/apps/new", g.newAppPage)
	g.mux.HandleFunc("POST "+Path+"/organizations/{org}/settings/apps/new", g.newAppPage)
	g.mux.HandleFunc("POST "+Path+"/settings/apps/create", g.newAppCreate)
	g.mux.HandleFunc("POST "+Path+"/api/app-manifests/{code}/conversions", g.convertManifest)
}

// newAppPage is GitHub's page that shows a posted manifest and creates the
// App on the person's Create.
func (g *GitHub) newAppPage(w http.ResponseWriter, r *http.Request) {
	var m manifestFields
	if err := json.Unmarshal([]byte(r.PostFormValue("manifest")), &m); err != nil || m.Name == "" || m.RedirectURL == "" {
		http.Error(w, "fakegithub: the manifest is missing or invalid", http.StatusBadRequest)
		return
	}
	owner := r.PathValue("org")
	if owner == "" {
		owner = "octo-dev"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = newAppTmpl.Execute(w, map[string]string{
		"Action": Path + "/settings/apps/create", "Name": m.Name, "Owner": owner, "Hook": m.Hook.URL,
		"Manifest": r.PostFormValue("manifest"), "State": r.URL.Query().Get("state"),
	})
}

// newAppCreate makes the App and sends the browser to the manifest's
// redirect_url with a code and the state it came with.
func (g *GitHub) newAppCreate(w http.ResponseWriter, r *http.Request) {
	var m manifestFields
	if err := json.Unmarshal([]byte(r.PostFormValue("manifest")), &m); err != nil || m.RedirectURL == "" {
		http.Error(w, "fakegithub: the manifest is missing or invalid", http.StatusBadRequest)
		return
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	code, err := randomToken()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	secret, err := randomToken()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hook, err := randomToken()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	g.mu.Lock()
	g.nextID++
	app := manifestApp{
		id: g.nextID, name: m.Name, owner: r.PostFormValue("owner"),
		clientID: "Iv1.local" + strconv.FormatInt(g.nextID, 10), secret: secret,
		webhookSecret: hook, pemS: string(pemBytes),
	}
	if g.manifests == nil {
		g.manifests = map[string]manifestApp{}
	}
	g.manifests[code] = app
	g.mu.Unlock()
	u, err := url.Parse(m.RedirectURL)
	if err != nil {
		http.Error(w, "fakegithub: bad redirect_url", http.StatusBadRequest)
		return
	}
	q := u.Query()
	q.Set("code", code)
	if s := r.PostFormValue("state"); s != "" {
		q.Set("state", s)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// convertManifest is POST /app-manifests/{code}/conversions: the App, once.
func (g *GitHub) convertManifest(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	g.mu.Lock()
	app, ok := g.manifests[code]
	delete(g.manifests, code)
	g.mu.Unlock()
	if !ok {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	slug := strings.ToLower(strings.Join(strings.Fields(app.name), "-"))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": app.id, "slug": slug, "name": app.name,
		"html_url":  "https://github.com/apps/" + slug,
		"client_id": app.clientID, "client_secret": app.secret,
		"webhook_secret": app.webhookSecret, "pem": app.pemS,
		"owner": map[string]string{"login": app.owner, "html_url": "https://github.com/" + app.owner},
	})
}

var newAppTmpl = template.Must(template.New("newapp").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Local GitHub: new GitHub App</title></head>
<body>
<h1>Local GitHub</h1>
<h2>Create GitHub App {{.Name}}</h2>
<p>Owner: {{.Owner}}</p>
<p>Webhook: {{.Hook}}</p>
<form method="post" action="{{.Action}}">
<input type="hidden" name="manifest" value="{{.Manifest}}">
<input type="hidden" name="state" value="{{.State}}">
<input type="hidden" name="owner" value="{{.Owner}}">
<button type="submit">Create GitHub App for {{.Owner}}</button>
</form>
</body></html>`))
