// Package authcmd implements `gs auth list`, `gs auth use` and `gs auth
// token`: inspecting the auth profiles on this machine, selecting which one
// answers, either globally (the default_profile pointer in
// ~/.config/gs/config.toml) or for one repository (the machine-local pin at
// <git-common-dir>/gs-profile), and handing the answering credential to an
// integration.
package authcmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"text/tabwriter"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// profileRow is one line of `gs auth list`.
type profileRow struct {
	Name   string
	Server string
	Handle string
}

// List prints every profile on this machine: name, server, handle, which
// one is the global default, and which one answers for wd (with the
// selector that picked it). Read-only: a broken selector (e.g. GS_PROFILE
// naming a ghost profile) is reported as a note instead of failing, so
// list stays usable for diagnosing exactly that state.
func List(w io.Writer, wd string) error {
	rows, err := collectRows()
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Fprintln(w, "no profiles; run `gs login` to create one")
		noteEnvToken(w)
		return nil
	}

	defaultName := config.DefaultProfileName
	if global, err := loadGlobalTolerant(); err != nil {
		return err
	} else if global != nil && global.DefaultProfile != "" {
		defaultName = global.DefaultProfile
	}

	active, activeErr := config.ResolveProfile(wd)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		marker := " "
		if activeErr == nil && row.Name == active.Name {
			marker = ">"
		}
		notes := ""
		if row.Name == defaultName {
			notes = appendNote(notes, "default")
		}
		if activeErr == nil && row.Name == active.Name {
			note := "answers here"
			if active.Source != config.SourceDefault {
				note += " via " + string(active.Source)
			}
			notes = appendNote(notes, note)
		}
		handle := row.Handle
		if handle == "" {
			handle = "-"
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\n", marker, row.Name, row.Server, handle, notes)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if activeErr != nil {
		fmt.Fprintf(w, "note: profile resolution fails here: %v\n", activeErr)
	}
	noteEnvToken(w)
	return nil
}

// noteEnvToken says when GS_TOKEN overrides every profile listed.
func noteEnvToken(w io.Writer) {
	if config.TokenFromEnv() {
		fmt.Fprintf(w, "note: %s is set, so gs signs in with it instead of a profile's token\n", config.TokenEnv)
	}
}

// Use selects the named profile: with pinRepo it pins the repository
// containing wd (machine-local, shared by the repo's linked worktrees);
// otherwise it sets the global default. The profile must exist — `use`
// selects identities, it never creates them.
func Use(w io.Writer, wd, name string, pinRepo bool) error {
	if err := config.ValidateProfileName(name); err != nil {
		return err
	}
	ok, err := config.ProfileExists(name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("profile %q does not exist; run `gs login --profile %s` to create it or `gs auth list` to see known profiles", name, name)
	}
	if pinRepo {
		if err := config.WriteRepoPin(wd, name); err != nil {
			return err
		}
		fmt.Fprintf(w, "repo pinned to profile %q (%s)\n", name, config.RepoPinPath(wd))
		fmt.Fprintln(w, "the pin is machine-local and shared by this repo's worktrees; a --profile flag or GS_PROFILE still overrides it")
		return nil
	}
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	global, err := loadGlobalTolerant()
	if err != nil {
		return err
	}
	if global == nil {
		global = &config.Config{}
	}
	if name == config.DefaultProfileName {
		// An empty pointer already means the default profile; keep the
		// global file minimal.
		global.DefaultProfile = ""
	} else {
		global.DefaultProfile = name
	}
	if err := config.SaveAt(dir, global); err != nil {
		return err
	}
	fmt.Fprintf(w, "default profile is now %q\n", name)
	return nil
}

func collectRows() ([]profileRow, error) {
	var rows []profileRow
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	if def, err := config.LoadFrom(dir); err == nil && (def.Server != "" || def.Token != "") {
		rows = append(rows, profileRow{Name: config.DefaultProfileName, Server: def.Server, Handle: def.Handle})
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	names, err := config.ListProfiles()
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		pdir, err := config.ProfileDir(name)
		if err != nil {
			return nil, err
		}
		cfg, err := config.LoadFrom(pdir)
		if err != nil {
			// A half-written profile should not hide the rest.
			rows = append(rows, profileRow{Name: name, Server: "(unreadable: " + err.Error() + ")"})
			continue
		}
		rows = append(rows, profileRow{Name: name, Server: cfg.Server, Handle: cfg.Handle})
	}
	return rows, nil
}

// loadGlobalTolerant reads the top-level config.toml, mapping "file
// missing" to nil.
func loadGlobalTolerant() (*config.Config, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	global, err := config.LoadFrom(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return global, nil
}

func appendNote(notes, add string) string {
	if notes == "" {
		return "(" + add + ")"
	}
	return notes[:len(notes)-1] + ", " + add + ")"
}

// tokenJSON is `gs auth token --json`.
type tokenJSON struct {
	Token   string `json:"token"`
	Server  string `json:"server"`
	Profile string `json:"profile"`
	// Source is what chose the credential: "GS_TOKEN", or the selector
	// that picked the profile ("--profile", "GS_PROFILE", "repo pin",
	// "default").
	Source string `json:"source"`
}

// Token prints the token gs would send from the current directory, exactly
// as every other command resolves it (GS_TOKEN, else --profile >
// GS_PROFILE > repo pin > default), followed by a newline; with asJSON, an
// object with the server and profile too. It is the one place gs prints a
// token, for integrations that call the API as the user without reading
// gs's files. Signed out is an error that names the profile.
func Token(w io.Writer, asJSON bool) error {
	cfg, p, err := config.LoadResolved()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil || cfg.Token == "" || cfg.Server == "" {
		name := p.Name
		if name == "" {
			name = config.DefaultProfileName
		}
		return &clierr.Error{
			Code: clierr.CodeNotSignedIn,
			Msg:  fmt.Sprintf("not signed in (profile %q); run `gs login`, or set %s and %s", name, config.TokenEnv, config.ServerEnv),
		}
	}
	if !asJSON {
		_, err := fmt.Fprintln(w, cfg.Token)
		return err
	}
	enc := json.NewEncoder(w)
	return enc.Encode(tokenJSON{Token: cfg.Token, Server: cfg.Server, Profile: p.Name, Source: string(p.Source)})
}
