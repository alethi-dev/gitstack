package review

import (
	"errors"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// loadOrInitManifest reads .gitstack/branch-reviews.json from workdir, or
// returns a fresh Manifest{Branch: branch} when the file is absent. The branch
// field is needed so the first Save doesn't write {branch: ""}.
func loadOrInitManifest(workdir, branch string) (*manifest.Manifest, error) {
	m, err := manifest.Load(workdir)
	if errors.Is(err, manifest.ErrNotFound) {
		return &manifest.Manifest{Branch: branch}, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}
