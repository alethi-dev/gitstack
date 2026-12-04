// Package repoedit edits a GitStack repo with no clone: `gs repo get`
// downloads chosen files into a folder and records the commit they came
// from, and `gs repo commit` sends back the ones that changed, which the
// server commits on that recorded commit (POST .../commits). A second
// commit from the same folder builds on the first.
package repoedit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// MetaFile is the record `gs repo get` leaves at the top of the folder.
// It is never sent: commit skips it, and get refuses to download a repo
// file of the same name over it.
const MetaFile = ".gs-repo.json"

// Meta is what the folder holds: the repo, the rev the files were asked
// for, the commit they are at (Base), the branch the last commit went to,
// and the repo paths get downloaded.
type Meta struct {
	Server string   `json:"server"`
	Repo   string   `json:"repo"`
	Rev    string   `json:"rev"`
	Base   string   `json:"base"`
	Branch string   `json:"branch,omitempty"`
	Files  []string `json:"files"`
}

// ErrNoMeta reports a folder `gs repo get` did not fill.
var ErrNoMeta = errors.New("no " + MetaFile)

// LoadMeta reads dir's record; ErrNoMeta when it has none.
func LoadMeta(dir string) (*Meta, error) {
	body, err := os.ReadFile(filepath.Join(dir, MetaFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoMeta
	}
	if err != nil {
		return nil, err
	}
	var m Meta
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("read %s: %w", filepath.Join(dir, MetaFile), err)
	}
	if m.Repo == "" || m.Base == "" {
		return nil, fmt.Errorf("%s names no repo or base commit", filepath.Join(dir, MetaFile))
	}
	return &m, nil
}

// SaveMeta writes dir's record.
func SaveMeta(dir string, m *Meta) error {
	slices.Sort(m.Files)
	m.Files = slices.Compact(m.Files)
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, MetaFile+".tmp")
	if err := os.WriteFile(tmp, append(body, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, MetaFile))
}
