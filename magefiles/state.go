//go:build mage

package main

import (
	"encoding/json"
	"os"

	"github.com/pkg/errors"
)

type UserInfo struct {
	Handle string `json:"handle"`
	Role   string `json:"role"`
}

type State struct {
	Port      int        `json:"port"`
	Repo      string     `json:"repo"`
	Branch    string     `json:"branch"`
	ServerPID int        `json:"server_pid"`
	UIURL     string     `json:"ui_url"`
	Users     []UserInfo `json:"users"`
}

func writeState(path string, s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return errors.Wrap(err, "marshal state")
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// readState returns the persisted state. A missing file yields an error that
// satisfies os.IsNotExist so callers can treat "not up" distinctly.
func readState(path string) (State, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, errors.Wrap(err, "unmarshal state")
	}
	return s, nil
}
