package gitcmd

import (
	"fmt"
	"strings"
)

// Signing describes how GitStack should ask git to sign newly-created commits.
type Signing struct {
	Enabled bool
	Key     string
	Format  string
	Program string
}

// Identity describes the author and committer environment for git plumbing.
type Identity struct {
	AuthorName     string
	AuthorEmail    string
	CommitterName  string
	CommitterEmail string
}

// CommitOptions groups commit identity and signing settings.
type CommitOptions struct {
	Identity Identity
	Signing  Signing
}

// WithFallback returns i with empty fields filled from fallback.
func (i Identity) WithFallback(fallback Identity) Identity {
	if i.AuthorName == "" {
		i.AuthorName = fallback.AuthorName
	}
	if i.AuthorEmail == "" {
		i.AuthorEmail = fallback.AuthorEmail
	}
	if i.CommitterName == "" {
		i.CommitterName = fallback.CommitterName
	}
	if i.CommitterEmail == "" {
		i.CommitterEmail = fallback.CommitterEmail
	}
	return i
}

// Env appends git author/committer environment variables for identity.
func Env(env []string, identity Identity) []string {
	if identity.AuthorName != "" {
		env = append(env, "GIT_AUTHOR_NAME="+identity.AuthorName)
	}
	if identity.AuthorEmail != "" {
		env = append(env, "GIT_AUTHOR_EMAIL="+identity.AuthorEmail)
	}
	if identity.CommitterName != "" {
		env = append(env, "GIT_COMMITTER_NAME="+identity.CommitterName)
	}
	if identity.CommitterEmail != "" {
		env = append(env, "GIT_COMMITTER_EMAIL="+identity.CommitterEmail)
	}
	return env
}

// WithSigningConfig appends git -c options needed for signing. The returned
// args must appear before the git subcommand name.
func WithSigningConfig(args []string, signing Signing) []string {
	if !signing.Enabled {
		return args
	}
	format := strings.ToLower(strings.TrimSpace(signing.Format))
	if format != "" {
		args = append(args, "-c", "gpg.format="+format)
	}
	if signing.Key != "" {
		args = append(args, "-c", "user.signingkey="+signing.Key)
	}
	if signing.Program != "" {
		args = append(args, "-c", signingProgramConfigKey(format)+"="+signing.Program)
	}
	return args
}

// CommitTreeSignArgs returns the commit-tree flags required to sign.
func CommitTreeSignArgs(signing Signing) []string {
	if !signing.Enabled {
		return nil
	}
	return []string{"-S"}
}

// RebaseSignArgs returns the rebase flags required to sign replayed commits.
func RebaseSignArgs(signing Signing) []string {
	if !signing.Enabled {
		return nil
	}
	return []string{"--gpg-sign"}
}

func signingProgramConfigKey(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "ssh":
		return "gpg.ssh.program"
	case "x509":
		return "gpg.x509.program"
	default:
		return "gpg.program"
	}
}

// NormalizeSigningFormat validates and canonicalizes git's supported signing
// formats. An empty format means git's default format.
func NormalizeSigningFormat(format string) (string, error) {
	format = strings.ToLower(strings.TrimSpace(format))
	switch format {
	case "", "openpgp", "ssh", "x509":
		return format, nil
	default:
		return "", fmt.Errorf("signing format must be openpgp, ssh, or x509")
	}
}
