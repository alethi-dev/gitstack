package githuboauth

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// ErrStateInvalid is returned by HandleCallback when the state param is
// missing, unknown, or expired.
var ErrStateInvalid = errors.New("oauth state invalid")

// ErrGitHubUnavailable is returned by HandleCallback when the OAuth
// exchange or the /user fetch fails for a transport-layer reason.
var ErrGitHubUnavailable = errors.New("github unavailable")

// ErrStateUnavailable is returned by HandleCallback when the pending-state
// store cannot answer (a shared store's database is unreachable). The
// state may still be there, so the HTTP layer answers a retryable 503.
var ErrStateUnavailable = errors.New("oauth state store unavailable")

// ErrProfileInvalid is returned by HandleCallback when GitHub returned a
// profile with an empty Login or zero ID.
var ErrProfileInvalid = errors.New("github profile invalid")

// ErrUsersUnavailable is returned by HandleCallback when the user-store
// read that classifies the caller as new vs existing failed. The failure
// must NOT be folded into "new user": that would burn signup-throttle
// budget on someone who already has an account, or (with the cap
// exhausted) bounce an existing user's login as signup_throttled. The
// HTTP layer maps it to a retryable 503; retrying once the store
// recovers succeeds.
var ErrUsersUnavailable = errors.New("user store unavailable")

// ErrGitHubNotSignIn is returned when the GitHub account is a user's
// connected account but not one of their sign-in methods: it signs no one
// in, and it cannot make a second account either. The HTTP layer maps it to
// the login page's github_not_sign_in.
var ErrGitHubNotSignIn = errors.New("github account is connected but not a sign-in method")

// CallbackInput is the pure-function input bundle. No http.ResponseWriter
// awareness — the HTTP layer wraps this.
type CallbackInput struct {
	Code   string
	State  string
	States *PendingStore
	Client Client
	Users  users.Store
	// Admission decides whether a new GitHub user may sign up: the gate,
	// invites, and the account-creation throttle. Existing users are never
	// asked.
	Admission signup.Admission

	// InviteToken is the raw invite token the browser carried into the
	// OAuth flow (stashed as a cookie by the /invite/<token> landing).
	// Empty when the caller did not arrive via an invite link.
	InviteToken string
}

// CallbackResult is the pure-function output: an existing account that
// signed in (User), or a new person the gate would admit (Signup).
type CallbackResult struct {
	// User is the existing account that signed in; nil for a new person.
	User *users.User
	// Signup is set instead of User when the GitHub account has no
	// GitStack account yet and admission would let it make one. Nothing
	// is created: the person picks a handle next, and CompleteSignup makes
	// the account. The HTTP layer keeps it pending and sets ExpiresAt.
	Signup *signup.Pending
	// Reauth is set instead of User and Signup when the state was a
	// re-authentication's (Pending.ReauthUser): nothing signed in.
	Reauth *ReauthResult
	// Link is set instead of the others when the state was a link's
	// (Pending.LinkUser): nothing signed in, nothing written.
	Link *LinkResult
	// Next is the post-sign-in redirect target. It is set on an error too
	// (once the state was consumed); see HandleCallback.
	Next string
}

// ReauthResult is a finished GitHub re-authentication: whom it was for and
// whom GitHub vouched for. The HTTP layer holds Proved to the session's
// user.
type ReauthResult struct {
	// For is the ULID the re-authentication was started for.
	For string
	// Proved is the ULID of the account the GitHub account signs in, ""
	// when it signs in none.
	Proved string
}

// LinkResult is a GitHub link's callback: whom it was started for and the
// GitHub account GitHub vouched for. The HTTP layer checks the browser is
// still For's, then links the account (users.Store.LinkGitHub).
type LinkResult struct {
	// For is the ULID the link was started for.
	For string
	// Account is the GitHub account to link.
	Account users.GitHubProfile
}

// HandleCallback is the pure core of /auth/github/callback. On an error
// after the state is consumed, the result still carries the sign-in's Next,
// so the login page the refusal lands on can send a retry back there.
func HandleCallback(ctx context.Context, in CallbackInput) (CallbackResult, error) {
	pending, ok, err := in.States.Take(ctx, in.State)
	if err != nil {
		return CallbackResult{}, fmt.Errorf("%w: %w", ErrStateUnavailable, err)
	}
	if !ok {
		return CallbackResult{}, ErrStateInvalid
	}
	res, err := handlePending(ctx, in, pending)
	if err != nil {
		// An admission refusal keeps the would-be signup, so the HTTP
		// layer can offer adding the GitHub account to an account the
		// person has instead.
		return CallbackResult{Next: pending.Next, Signup: res.Signup}, err
	}
	return res, nil
}

// handlePending is HandleCallback for a consumed pending sign-in.
func handlePending(ctx context.Context, in CallbackInput, pending Pending) (CallbackResult, error) {
	tok, err := in.Client.Exchange(ctx, in.Code)
	if err != nil {
		return CallbackResult{}, fmt.Errorf("%w: %v", ErrGitHubUnavailable, err)
	}
	gh, err := in.Client.GetUser(ctx, tok)
	if err != nil {
		return CallbackResult{}, fmt.Errorf("%w: %v", ErrGitHubUnavailable, err)
	}
	if gh.ID == 0 || gh.Login == "" {
		return CallbackResult{}, ErrProfileInvalid
	}
	if pending.ReauthUser != "" {
		return reauthResult(ctx, in.Users, gh, pending)
	}
	if pending.LinkUser != "" {
		// A link reads and writes nothing here: the account is linked
		// only once the HTTP layer has the browser's session in hand.
		return CallbackResult{Link: &LinkResult{For: pending.LinkUser, Account: gh}, Next: pending.Next}, nil
	}

	// New-vs-existing is a load-bearing branch: a new person goes to
	// admission, an existing one just signs in. A failed read is therefore
	// an explicit error, never "no such user".
	u, err := resolveGitHub(ctx, in.Users, gh)
	if err != nil {
		return CallbackResult{}, err
	}
	if u != nil {
		return CallbackResult{User: u, Next: pending.Next}, nil
	}

	// A new person: would admission let them in (#170, #249)? Nothing is
	// spent yet; CompleteSignup admits for real once they pick a handle.
	req := signup.Request{Method: signup.MethodGitHub, GitHubLogin: gh.Login}
	if err := in.Admission.Check(ctx, req, in.InviteToken); err != nil {
		// The refusal is about making an account; the GitHub account may
		// still go to one the person has. It comes back with the error,
		// with no invite (none admitted it).
		return CallbackResult{Signup: &signup.Pending{
			Method: signup.MethodGitHub, GitHub: gh, Next: pending.Next,
		}}, err
	}
	return CallbackResult{
		Signup: &signup.Pending{
			Method:          signup.MethodGitHub,
			GitHub:          gh,
			Handle:          pending.Handle,
			InviteToken:     in.InviteToken,
			Next:            pending.Next,
			UTM:             pending.UTM,
			LandingReferrer: pending.LandingReferrer,
		},
		Next: pending.Next,
	}, nil
}

// SignupInput is the last step of a GitHub signup: the person picked a
// handle for the account GitHub vouched for.
type SignupInput struct {
	Pending signup.Pending
	// Handle is the picked handle, normalized (signup.NormalizeHandle).
	Handle    string
	Users     users.Store
	Admission signup.Admission
}

// SignupResult is the account CompleteSignup signed in.
type SignupResult struct {
	User *users.User
	// NewUser is false when the GitHub account already had an account by
	// the time the signup finished (another tab finished it first); that
	// account just signs in.
	NewUser bool
}

// CompleteSignup creates the account: the handle's syntax and reserved
// names (signup.ErrHandleInvalid, signup.ErrHandleReserved), admission for
// real (the gate, the invite claim, the throttle), then the insert, which
// claims the handle (signup.ErrHandleTaken when someone holds it). A refused
// handle spends no invite.
func CompleteSignup(ctx context.Context, in SignupInput) (SignupResult, error) {
	gh := in.Pending.GitHub
	existing, err := resolveGitHub(ctx, in.Users, gh)
	if err != nil {
		return SignupResult{}, err
	}
	if existing != nil {
		return SignupResult{User: existing}, nil
	}

	switch signup.ValidateHandle(in.Handle) {
	case signup.HandleReserved:
		return SignupResult{}, signup.ErrHandleReserved
	case signup.HandleInvalid:
		return SignupResult{}, signup.ErrHandleInvalid
	}

	adm, err := in.Admission.Admit(ctx, signup.Request{Method: signup.MethodGitHub, GitHubLogin: gh.Login}, in.Pending.InviteToken)
	if err != nil {
		return SignupResult{}, err
	}
	created, err := in.Users.Create(ctx, users.NewGitHubUser(gh, in.Handle, adm.InvitedBy))
	if err != nil {
		// Provisioning failed after the claim: refund the invite.
		adm.Release(ctx)
		switch {
		case errors.Is(err, users.ErrHandleTaken):
			return SignupResult{}, signup.ErrHandleTaken
		case errors.Is(err, users.ErrGitHubAccountTaken):
			return SignupResult{}, ErrGitHubNotSignIn
		case errors.Is(err, users.ErrIdentityTaken):
			// Another tab finished this signup first: that account
			// signs in.
			existing, err := resolveGitHub(ctx, in.Users, gh)
			if err != nil {
				return SignupResult{}, err
			}
			if existing != nil {
				return SignupResult{User: existing}, nil
			}
		}
		return SignupResult{}, fmt.Errorf("create: %w", err)
	}
	adm.Complete(ctx, created.ULID)
	log.InfoContext(ctx, "signup", "handle", created.Handle, "github_login", gh.Login)
	return SignupResult{User: created, NewUser: true}, nil
}

// resolveGitHub is the account the GitHub account gh signs in, its GitHub
// profile refreshed, or nil for a GitHub account no account has. One that
// is only someone's connected account is ErrGitHubNotSignIn: it is theirs,
// so it cannot sign up again. A failed read is ErrUsersUnavailable.
func resolveGitHub(ctx context.Context, us users.Store, gh users.GitHubProfile) (*users.User, error) {
	id := users.GitHubIdentity(gh.ID, gh.Login)
	_, ok, err := us.ByIdentity(ctx, id.Method, id.Provider, id.Subject)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUsersUnavailable, err)
	}
	if ok {
		// The sign-in refreshes the GitHub profile.
		u, err := us.RefreshGitHub(ctx, gh)
		if errors.Is(err, users.ErrNotFound) {
			// The sign-in was unlinked since the lookup.
			return nil, ErrGitHubNotSignIn
		}
		if err != nil {
			return nil, fmt.Errorf("refresh github: %w", err)
		}
		return u, nil
	}
	_, connected, err := us.ByGitHubID(ctx, gh.ID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUsersUnavailable, err)
	}
	if connected {
		return nil, ErrGitHubNotSignIn
	}
	return nil, nil
}

// reauthResult is a re-authentication's callback: the account GitHub
// account gh signs in, read only (a re-authentication refreshes nothing,
// and a GitHub account that is someone else's must not touch their row).
func reauthResult(ctx context.Context, us users.Store, gh users.GitHubProfile, pending Pending) (CallbackResult, error) {
	id := users.GitHubIdentity(gh.ID, gh.Login)
	u, ok, err := us.ByIdentity(ctx, id.Method, id.Provider, id.Subject)
	if err != nil {
		return CallbackResult{}, fmt.Errorf("%w: %v", ErrUsersUnavailable, err)
	}
	res := &ReauthResult{For: pending.ReauthUser}
	if ok {
		res.Proved = u.ULID
	}
	return CallbackResult{Reauth: res, Next: pending.Next}, nil
}
