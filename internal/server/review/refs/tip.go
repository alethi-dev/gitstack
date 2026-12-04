package refs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// ErrNoSuchRef signals that the requested ref doesn't exist yet.
var ErrNoSuchRef = errors.New("ref does not exist")

// ReadTip returns the current SHA at refName, or ErrNoSuchRef if absent.
func ReadTip(ctx context.Context, bare, refName string) (string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"rev-parse", "--verify", "--quiet", refName)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 && errb.Len() == 0 {
			return "", ErrNoSuchRef
		}
		return "", fmt.Errorf("rev-parse: %w\n%s", err, errb.String())
	}
	sha := strings.TrimSpace(out.String())
	if sha == "" {
		return "", ErrNoSuchRef
	}
	return sha, nil
}
