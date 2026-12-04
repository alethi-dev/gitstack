package review

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/serverstate"
)

// ciShownFileName is the file in the gs config folder (~/.config/gs) that
// holds, for each lane review whose CI approval was refused for changing
// CI setup files (ci_files_changed), the tip whose files gs printed.
// gs review ci --allow-ci-changes confirms that tip and no other, so the
// flag never runs CI files nobody was shown. One file per machine covers
// every clone and worktree, and a maintainer with no clone.
const ciShownFileName = "ci-shown.json"

type ciShownFile struct {
	// Tips maps ciShownKey to the tip SHA.
	Tips map[string]string `json:"tips"`
}

// ciShownKey keys an entry by the server's origin, the repo and the
// review.
func ciShownKey(server, repo, reviewID string) string {
	return serverstate.Key(server) + " " + repo + " " + reviewID
}

func ciShownPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ciShownFileName), nil
}

// ciShownTip is the tip gs last printed CI files for on the review, or ""
// when it has none. A missing, unreadable or malformed file has none.
func ciShownTip(server, repo, reviewID string) string {
	path, err := ciShownPath()
	if err != nil {
		return ""
	}
	return loadCIShown(path)[ciShownKey(server, repo, reviewID)]
}

// recordCIShown remembers tip as the one gs printed CI files for on the
// review, replacing any earlier one.
func recordCIShown(server, repo, reviewID, tip string) error {
	if tip == "" {
		return errors.New("the server named no tip")
	}
	return updateCIShown(server, repo, reviewID, tip)
}

// forgetCIShown drops the review's entry: its approval went through, or
// the review moved past the tip.
func forgetCIShown(server, repo, reviewID string) error {
	return updateCIShown(server, repo, reviewID, "")
}

func updateCIShown(server, repo, reviewID, tip string) error {
	path, err := ciShownPath()
	if err != nil {
		return err
	}
	tips := loadCIShown(path)
	key := ciShownKey(server, repo, reviewID)
	if tips[key] == tip {
		return nil
	}
	if tip == "" {
		delete(tips, key)
	} else {
		tips[key] = tip
	}
	return saveCIShown(path, tips)
}

func loadCIShown(path string) map[string]string {
	var f ciShownFile
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &f)
	}
	if f.Tips == nil {
		f.Tips = map[string]string{}
	}
	return f.Tips
}

// saveCIShown writes the file through a temp file and a rename, so a
// reader never sees half of it.
func saveCIShown(path string, tips map[string]string) error {
	data, err := json.MarshalIndent(ciShownFile{Tips: tips}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ci-shown-*.json")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	err = errors.Join(werr, cerr)
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
