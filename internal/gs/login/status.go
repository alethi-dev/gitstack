package login

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// WhoAmI is `gs whoami --json`: who the answering profile signs in as.
type WhoAmI struct {
	Handle  string `json:"handle"`
	ULID    string `json:"ulid"`
	Server  string `json:"server"`
	Profile string `json:"profile"`
}

// Status prints the current login summary: the answering auth profile,
// handle, server URL, and the caller's registered devices. The CLI binding
// (cmd/gs/main.go) passes os.Stdout; tests pass a *bytes.Buffer. asJSON
// prints a WhoAmI document instead.
//
// Signed out, or with a token the server does not accept, it fails with a
// clierr.Error (not_signed_in, token_rejected) so gs exits non-zero: the
// human summary is already printed (the error is Reported), and under
// --json the error envelope is the only output.
func Status(w io.Writer, asJSON bool) error {
	cfg, prof, err := clientconfig.LoadResolved()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || os.IsNotExist(err) {
			msg := fmt.Sprintf("Not signed in%s.", profileSuffix(prof))
			if !asJSON {
				fmt.Fprintln(w, msg)
			}
			return &clierr.Error{Code: clierr.CodeNotSignedIn, Msg: msg, Hint: "gs login", Reported: !asJSON}
		}
		return err
	}
	meRaw, err := getMe(context.Background(), cfg)
	if err != nil {
		if !asJSON {
			fmt.Fprintf(w, "Profile: %s\nServer: %s\nToken: present, but /api/v1/me failed: %s\n", describeProfile(prof), cfg.Server, render.Safe(err.Error()))
		}
		e := &clierr.Error{Code: clierr.Code(err), Msg: "/api/v1/me failed: " + err.Error(), Reported: !asJSON}
		if e.Code == clierr.CodeTokenRejected {
			e.Msg, e.Hint = "the server rejected this profile's token", "gs login"
		}
		return e
	}
	var me struct {
		ULID, Handle, Name string
	}
	if err := json.Unmarshal(meRaw, &me); err != nil {
		return fmt.Errorf("decode me: %w", err)
	}
	if asJSON {
		name := prof.Name
		if name == "" {
			name = clientconfig.DefaultProfileName
		}
		return json.NewEncoder(w).Encode(WhoAmI{Handle: me.Handle, ULID: me.ULID, Server: cfg.Server, Profile: name})
	}
	devRaw, _ := getBearer(context.Background(), cfg.Server+"/api/v1/devices", cfg.Token)
	var devs []struct {
		ULID       string `json:"ulid"`
		Name       string `json:"name"`
		CreatedAt  string `json:"created_at"`
		LastSeenAt string `json:"last_seen_at"`
	}
	_ = json.Unmarshal(devRaw, &devs)

	fmt.Fprintf(w, "Signed in as %s (ulid: %s)\nProfile:     %s\nServer:      %s\n", render.SafeLine(me.Handle), render.SafeLine(me.ULID), describeProfile(prof), cfg.Server)
	if len(devs) == 0 {
		fmt.Fprintln(w, "Devices:     none")
	} else {
		fmt.Fprintln(w, "Devices:")
		for _, d := range devs {
			fmt.Fprintf(w, "  - %s  (ulid=%s, last_seen=%s)\n", render.SafeLine(d.Name), d.ULID, d.LastSeenAt)
		}
	}
	return nil
}

// meError is a failed GET /api/v1/me, coded for --json.
type meError struct {
	status int
	body   string
}

func (e *meError) Error() string {
	return fmt.Sprintf("status %d: %s", e.status, render.SafeLine(e.body))
}

func (e *meError) ErrorCode() string { return clierr.APICode(e.status, "") }

// getMe asks the server who the profile's token belongs to.
func getMe(ctx context.Context, cfg *clientconfig.Config) ([]byte, error) {
	raw, status, err := getBearerStatus(ctx, cfg.Server+"/api/v1/me", cfg.Token)
	switch {
	case err != nil:
		return nil, gshttp.WrapConnErr(err, cfg.Server, "GET /api/v1/me")
	case status < http.StatusOK || status >= http.StatusMultipleChoices:
		return nil, &meError{status: status, body: string(raw)}
	}
	return raw, nil
}

// describeProfile renders "name (via selector)" for the answering profile;
// the plain profile name when it was the fallback default.
func describeProfile(p clientconfig.ResolvedProfile) string {
	if p.Name == "" {
		return clientconfig.DefaultProfileName
	}
	if p.Source == clientconfig.SourceDefault {
		return p.Name
	}
	return fmt.Sprintf("%s (via %s)", p.Name, p.Source)
}

// profileSuffix is describeProfile for the "Not signed in" line: empty for
// the plain default so the historical message stays byte-identical.
func profileSuffix(p clientconfig.ResolvedProfile) string {
	if p.Name == "" || (p.Name == clientconfig.DefaultProfileName && p.Source == clientconfig.SourceDefault) {
		return ""
	}
	return " (profile " + describeProfile(p) + ")"
}
