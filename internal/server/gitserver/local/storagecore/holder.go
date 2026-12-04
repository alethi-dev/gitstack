package storagecore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DeploymentEnv names the deployment a process runs as on Railway: it
// changes with every deploy and stays the same when Railway restarts a
// crashed process of the same deploy.
const DeploymentEnv = "RAILWAY_DEPLOYMENT_ID"

// ReplicaEnv names the replica a process runs as on Railway: the replicas
// of one deploy share its deployment id and differ in this.
const ReplicaEnv = "RAILWAY_REPLICA_ID"

// ProcessHolder is the lease holder a server process writes as under the
// storage core: base, the core folder's holder id (HolderID), joined
// to what tells this process from the server's other processes: the
// deployment id (DeploymentEnv) where getenv has one, with the replica id
// (ReplicaEnv) when it is set, else the machine's boot id, else a random
// id of this process.
//
// Install frees every lease its holder holds (refstore.
// ReleaseHolderLeases). With the core folder's id alone, a deploy's new
// process would free the leases of the old one still draining, and so
// fence the old one's writes in flight. Per deployment, a new deploy's
// process frees nothing of the old one's, whose leases expire on their own
// once it exits, while a crashed process restarted in the same deploy
// (or, off Railway, on the same boot) still frees what it left at once.
// Two live processes never share a holder: one core folder runs one serve
// at a time (instancelock), a deploy's two processes differ in their
// deployment id, and the replicas of one deploy, which share it, differ
// in their replica id.
func ProcessHolder(base string, getenv func(string) string) string {
	if id := cleanID(getenv(DeploymentEnv)); id != "" {
		if r := cleanID(getenv(ReplicaEnv)); r != "" {
			return base + "-d" + id + "-r" + r
		}
		return base + "-d" + id
	}
	if id := cleanID(bootID()); id != "" {
		return base + "-b" + id
	}
	return base + "-p" + processID
}

// processID is this process's random id, the last resort of
// ProcessHolder: a restarted process then waits out its predecessor's
// leases instead of freeing them.
var processID = func() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}()

// cleanID keeps an id's letters, digits and dashes, at most 64 of them:
// a holder is written into Postgres and the log.
func cleanID(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if b.Len() == 64 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		}
	}
	return b.String()
}

// holderFile is the identity's file in the holder folder.
const holderFile = "holder"

// HolderID returns the holder id of the server whose storage core folder
// is dir (config.StorageConfig.CoreFolder), creating it on first use: the
// host name and a random suffix, kept in <dir>/holder. ProcessHolder adds
// what tells this process from the server's others. One live server at a
// time runs over a core folder: serve holds the folder's exclusive
// instance lock (internal/server/instancelock) for its lifetime, so two
// servers never share an id as long as the file is never copied from one
// core folder to another. The id lives as long as the repo caches beside
// it: a restarted server finds it and frees the leases its dead process
// left at once, and a server on a new disk makes a new one.
func HolderID(dir string) (string, error) {
	path := filepath.Join(dir, holderFile)
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	host, _ := os.Hostname()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := fmt.Sprintf("%s-%s", host, hex.EncodeToString(b[:]))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return id, nil
}
