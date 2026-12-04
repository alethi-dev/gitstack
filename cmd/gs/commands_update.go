package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/selfupdate"
	"github.com/alethi-dev/gitstack/internal/gs/serverfloor"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
	"github.com/alethi-dev/gitstack/internal/releasetrust"
)

// updateTimeout bounds a whole gs update: the release list, the signed
// files and the archive.
const updateTimeout = 5 * time.Minute

// The repo, the asset pattern, the root key and the floor key list are
// compiled in (internal/releasetrust, package release). Tests swap these;
// nothing else does, and no environment variable reaches them.
var (
	newUpdater = func() selfupdate.Updater {
		return selfupdate.New(releasetrust.Source{Client: gshttp.PublicClient(updateTimeout), UserAgent: "gs/" + buildinfo.Version})
	}
	updateExecutable = os.Executable
	updateStamped    = buildinfo.Stamped
	updateGOOS       = runtime.GOOS
	updateServer     = activeServerVersion
)

func updateCommand() *cli.Command {
	return &cli.Command{
		Name:      "update",
		Usage:     "Upgrade gs to a newer signed release",
		ArgsUsage: "[version]",
		Description: "With no version, installs the newest release the active profile's server supports.\n" +
			"A version names a release to install; gs update never installs an older one.\n" +
			"A gs that Homebrew, Scoop or a .deb/.rpm installed is upgraded with those instead.",
		Flags: []cli.Flag{
			&cli.BoolFlag{Name: "check", Usage: "say what would happen, change nothing"},
		},
		Action: updateAction,
	}
}

// updateManagedError refuses to replace a gs something else installed.
type updateManagedError struct{ owner selfupdate.Owner }

func (e *updateManagedError) ErrorCode() string { return "update_managed" }
func (e *updateManagedError) Error() string     { return e.owner.Instruction() }

func updateAction(ctx context.Context, c *cli.Command) error {
	if c.NArg() > 1 {
		return fmt.Errorf("gs update takes at most one version, got %d arguments", c.NArg())
	}
	want := strings.TrimPrefix(c.Args().First(), "v")
	check := c.Bool("check")
	w := commandWriter(c)

	exe, err := updateExecutable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return fmt.Errorf("finding this gs: %w", err)
	}
	if owner := selfupdate.DetectOwner(exe, updateGOOS, updateStamped()); owner != selfupdate.OwnerSelf {
		if check {
			_, err := fmt.Fprintln(w, owner.Instruction())
			return err
		}
		return &updateManagedError{owner: owner}
	}

	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	server, serverVersion := updateServer(ctx)
	u := newUpdater()
	choice, err := u.Choose(ctx, want, serverVersion)
	if err != nil {
		return err
	}
	printChoice(w, choice, server, serverVersion)
	if choice.Target == "" {
		return nil
	}
	if check {
		_, err := fmt.Fprintf(w, "gs update would replace gs %s at %s with gs %s.\n", choice.Current, exe, choice.Target)
		return err
	}
	archive, err := u.Download(ctx, choice)
	if err != nil {
		return err
	}
	bin, err := selfupdate.ExtractGS(archive)
	if err != nil {
		return err
	}
	if err := selfupdate.Install(exe, bin); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "Updated gs %s to %s at %s.\n", choice.Current, choice.Target, exe)
	return err
}

// printChoice says which release gs update picked and why another was
// passed over.
func printChoice(w io.Writer, c selfupdate.Choice, server, serverVersion string) {
	host := serverHost(server)
	switch {
	case c.TargetNeeds != "":
		fmt.Fprintf(w, "gs %s needs a server running %s or newer, and %s runs %s.\n", c.Target, c.TargetNeeds, host, serverVersion)
	case c.NewestNeeds != "" && c.Target != "":
		fmt.Fprintf(w, "gs %s needs a server running %s or newer, and %s runs %s. Choosing gs %s.\n",
			c.Newest, c.NewestNeeds, host, serverVersion, c.Target)
	case c.NewestNeeds != "":
		fmt.Fprintf(w, "gs %s needs a server running %s or newer, and %s runs %s. gs %s is the newest release it supports.\n",
			c.Newest, c.NewestNeeds, host, serverVersion, c.Current)
	case c.Target == "":
		fmt.Fprintf(w, "gs %s is up to date.\n", c.Current)
	}
}

func serverHost(server string) string {
	if k := serverstate.Key(server); k != "" {
		return strings.TrimPrefix(strings.TrimPrefix(k, "https://"), "http://")
	}
	return "the server"
}

// activeServerVersion is the active profile's server and the version it
// runs: the one recorded in the last hour, else what its health endpoint
// says, else the last one recorded. Both are "" with no server configured;
// the version is "" when it cannot be learned.
func activeServerVersion(ctx context.Context) (string, string) {
	cfg, err := config.Load()
	if err != nil || cfg.Server == "" {
		return "", ""
	}
	path := serverstate.DefaultPath()
	e := serverstate.Get(path, cfg.Server)
	if e.Version != "" && time.Since(e.SeenAt) < time.Hour {
		return cfg.Server, e.Version
	}
	v, err := serverfloor.Probe(ctx, cfg.Server)
	var outdated *gshttp.OutdatedError
	switch {
	case errors.As(err, &outdated):
		v = outdated.ServerVersion
	case err != nil:
		v = e.Version
	}
	return cfg.Server, v
}
