package githuboauth

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	githuboauth2 "golang.org/x/oauth2/github"
)

// githubAPI answers GitHub's /user and /user/emails from canned bodies; an
// empty emails body answers /user/emails with a 403, as GitHub does for a
// token without the user:email scope.
type githubAPI struct {
	user, emails string
}

func (g githubAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, ""
	switch req.URL.Path {
	case "/user":
		status, body = http.StatusOK, g.user
	case "/user/emails":
		status, body = http.StatusForbidden, `{"message":"forbidden"}`
		if g.emails != "" {
			status, body = http.StatusOK, g.emails
		}
	}
	return &http.Response{
		StatusCode: status, Body: io.NopCloser(strings.NewReader(body)),
		Header: http.Header{"Content-Type": {"application/json"}}, Request: req,
	}, nil
}

func TestGetUserVerifiedEmails(t *testing.T) {
	const user = `{"id":7,"login":"joel","name":"","email":null}`
	const emails = `[
		{"email":"joel@personal.example","primary":true,"verified":true},
		{"email":"joel@work.example","primary":false,"verified":true},
		{"email":"typo@work.example","primary":false,"verified":false},
		{"email":"7+joel@users.noreply.github.com","primary":false,"verified":true}
	]`
	c := &httpClient{httpc: &http.Client{Transport: githubAPI{user: user, emails: emails}}}
	gh, err := c.GetUser(context.Background(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if gh.Email != "joel@personal.example" {
		t.Errorf("Email = %q; want the primary verified email", gh.Email)
	}
	want := []string{"joel@personal.example", "joel@work.example", "7+joel@users.noreply.github.com"}
	if !slices.Equal(gh.VerifiedEmails, want) {
		t.Errorf("VerifiedEmails = %v; want %v (unverified left out)", gh.VerifiedEmails, want)
	}

	// A public email stays the account email; the list is still read.
	c = &httpClient{httpc: &http.Client{Transport: githubAPI{
		user: `{"id":7,"login":"joel","email":"public@example.com"}`, emails: emails,
	}}}
	if gh, err = c.GetUser(context.Background(), "tok"); err != nil {
		t.Fatal(err)
	}
	if gh.Email != "public@example.com" || !slices.Equal(gh.VerifiedEmails, want) {
		t.Errorf("with a public email: Email %q, VerifiedEmails %v", gh.Email, gh.VerifiedEmails)
	}

	// A refused /user/emails still signs the user in, with the list
	// unknown (nil) so the stored emails are kept.
	c = &httpClient{httpc: &http.Client{Transport: githubAPI{user: user}}}
	if gh, err = c.GetUser(context.Background(), "tok"); err != nil {
		t.Fatal(err)
	}
	if gh.VerifiedEmails != nil || gh.Email != "" {
		t.Errorf("refused /user/emails: Email %q, VerifiedEmails %#v; want empty and nil", gh.Email, gh.VerifiedEmails)
	}

	// None verified is an empty list, not an unknown one.
	c = &httpClient{httpc: &http.Client{Transport: githubAPI{
		user: user, emails: `[{"email":"x@example.com","primary":true,"verified":false}]`,
	}}}
	if gh, err = c.GetUser(context.Background(), "tok"); err != nil {
		t.Fatal(err)
	}
	if gh.VerifiedEmails == nil || len(gh.VerifiedEmails) != 0 {
		t.Errorf("none verified: VerifiedEmails = %#v; want an empty, non-nil list", gh.VerifiedEmails)
	}
}

// Endpoints count only as a whole: without a token URL the client talks to
// github.com as it would with none, never through the given transport.
func TestPartialEndpointsAreIgnored(t *testing.T) {
	cfg := Config{ClientID: "c", ClientSecret: "s", CallbackURL: "https://gs.example/cb", Endpoints: Endpoints{
		AuthorizeURL: "/elsewhere", APIBaseURL: "https://api.elsewhere.example", Transport: githubAPI{},
	}}
	if got := cfg.AuthorizeURL(); got != githubAuthorizeURL {
		t.Errorf("AuthorizeURL = %q; want github.com's", got)
	}
	c := NewClient(cfg).(*httpClient)
	if c.api != "" || c.oauth.Endpoint.TokenURL != githuboauth2.Endpoint.TokenURL {
		t.Errorf("api %q, token URL %q; want github.com's", c.api, c.oauth.Endpoint.TokenURL)
	}
}
