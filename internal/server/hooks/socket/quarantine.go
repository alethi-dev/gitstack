package socket

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// Quarantine is an object directory a server push writes its new objects
// into before any gate has accepted them, the way receive-pack writes a
// pushed pack into objects/tmp_objdir-incoming-*: git commands run with
// Env() write there and read the repo's own objects as an alternate. The
// objects reach the repo only through Migrate, which AcceptServerPush calls
// once every gate passed; Remove deletes whatever is left. The directory
// name starts with tmp_, so the scratch sweep removes one a crash leaves
// behind.
type Quarantine struct {
	Dir     string
	objects string
}

// NewQuarantine makes an empty quarantine inside bare's object directory,
// on the same file system, so Migrate is a rename.
func NewQuarantine(bare string) (*Quarantine, error) {
	objects := filepath.Join(bare, "objects")
	dir, err := os.MkdirTemp(objects, "tmp_objdir-commit-")
	if err != nil {
		return nil, fmt.Errorf("make object quarantine: %w", err)
	}
	return &Quarantine{Dir: dir, objects: objects}, nil
}

// Env is the environment that points a git command at the quarantine.
// The repo's objects are quoted (gitcmd.AlternatesEnv), so a repo path
// holding ':' stays one alternate.
func (q *Quarantine) Env() []string {
	return []string{"GIT_OBJECT_DIRECTORY=" + q.Dir, gitcmd.AlternatesEnv(q.objects)}
}

func (q *Quarantine) envMap() map[string]string {
	m := map[string]string{}
	for _, kv := range q.Env() {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// Migrate moves the quarantined objects into the repo, as receive-pack's
// tmp_objdir_migrate does: loose objects first, then each pack before its
// index, so a reader never finds an index whose pack is missing. An object
// the repo already has is dropped.
func (q *Quarantine) Migrate() error {
	var loose, packs []string
	err := filepath.WalkDir(q.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(q.Dir, p)
		if err != nil {
			return err
		}
		if strings.HasPrefix(rel, "pack"+string(filepath.Separator)) {
			packs = append(packs, rel)
		} else {
			loose = append(loose, rel)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read object quarantine: %w", err)
	}
	sort.SliceStable(packs, func(i, j int) bool { return packRank(packs[i]) < packRank(packs[j]) })
	for _, rel := range append(loose, packs...) {
		dst := filepath.Join(q.objects, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("migrate %s: %w", rel, err)
		}
		if _, err := os.Stat(dst); err == nil {
			continue // the repo already has it
		}
		if err := os.Rename(filepath.Join(q.Dir, rel), dst); err != nil {
			return fmt.Errorf("migrate %s: %w", rel, err)
		}
	}
	return nil
}

// packRank orders a pack's files: the pack, then its reverse index and
// the rest, the index last.
func packRank(rel string) int {
	switch filepath.Ext(rel) {
	case ".pack":
		return 0
	case ".idx":
		return 2
	}
	return 1
}

// Remove deletes the quarantine and anything still in it.
func (q *Quarantine) Remove() {
	if q == nil {
		return
	}
	// Best-effort: the scratch sweep removes a leftover later.
	_ = os.RemoveAll(q.Dir)
}
