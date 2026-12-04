package repocache

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The link (binding) of a bucket to a database (docs/design/2026-10-17-
// cloud-storage.md, "Deletion safety"). Deleting jobs decide what to
// delete by asking Postgres what the bucket's files are for. Pointed at
// the wrong pair (a dev server's database on the production bucket, two
// environments sharing a bucket, a wrong URL, a copy of the production
// database) they would delete real repos. So the bucket holds a marker
// file with an id and the identity of the database it belongs to (the
// cluster's system identifier and the database's name), the database
// holds the same in storage_binding, and every deleting job checks that
// both match each other and the database it is connected to before it
// deletes anything (VerifyBinding). A copy carries the binding row, but
// not the identity: CREATE DATABASE ... TEMPLATE gives another name, a
// dump restored elsewhere another system identifier.
//
// Only an operator links the two, by hand, once per environment: gsadmin
// storage bind runs Bind. The server writes the marker only for a new
// install over a folder store (BindNew), where neither half exists and
// the folder holds nothing. At start it
// reads the marker by its exact name, never by listing the bucket
// (CheckLink): a marker that names another database stops the storage
// core from starting; no marker yet, or one from before identities were
// recorded, starts it unlinked, with every delete refused until the
// operator binds.

// BindingKey is the marker's key at the root of the bucket.
const BindingKey = "gitstack-binding"

var (
	// ErrUnbound is returned by VerifyBinding when the database or the
	// bucket has no binding, or one from before identities were recorded:
	// the two are not linked yet.
	ErrUnbound = errors.New("repocache: not linked: run gsadmin storage bind")
	// ErrBindingMismatch is returned when the bucket's marker, the
	// database's row and the database itself do not all name one binding:
	// they belong to different setups, or this database is a copy.
	ErrBindingMismatch = errors.New("repocache: the bucket belongs to another database")
	// ErrBucketInUse is returned by CheckLink for a bucket whose marker
	// this database has no record of.
	ErrBucketInUse = errors.New("repocache: the bucket is linked to a database that is not this one")
	// ErrMarkerExists is returned by Bind for a bucket whose marker is not
	// this database's own: this database has no row for it, or the marker
	// and the row name another database (a copy, a restore) or none (made
	// before identities were recorded). The wrong-database case looks just
	// like this, so only an operator adopting the marker by its id
	// (BindOptions.Adopt) gets past it.
	ErrMarkerExists = errors.New("repocache: the bucket's marker is not this database's own")
	// ErrMarkerMissing is returned by BindNew for a database linked to a
	// store and a folder store with no marker: the folder is not the one
	// the database was linked to (a wrong path, a data volume recreated,
	// a restore that did not put the folder back). Started, the core
	// would serve every repo without its files and take pushes into it.
	ErrMarkerMissing = errors.New("repocache: this database is linked to an object folder, and this folder has no marker")
	// ErrBucketNotEmpty is returned by Bind for a bucket with no marker
	// whose repos/ holds a file this database never recorded, unless
	// BindOptions.Force: a fresh link belongs in a bucket that holds
	// nothing, or only this database's own copies.
	ErrBucketNotEmpty = errors.New("repocache: the bucket already holds repo files this database did not write, and no marker")
)

// BindOptions configures Bind.
type BindOptions struct {
	// Adopt is the operator's word that this database owns the bucket
	// whose marker holds this id: the row is made (or its identity
	// recorded) from it, and the marker rewritten with this database's
	// identity. It must equal the marker's id; "" adopts nothing.
	Adopt string
	// Force links a bucket with no marker whose repos/ holds a file this
	// database never recorded.
	Force bool
}

// BindResult says what Bind did.
type BindResult struct {
	// ID is the binding id the marker and the row now both hold.
	ID string
	// Identity is the database they both name.
	Identity refstore.Identity
	// WroteMarker and CreatedRow say which half this call made; neither
	// means the two were linked already. Adopted is true when this call
	// took over an existing marker (BindOptions.Adopt).
	WroteMarker bool
	CreatedRow  bool
	Adopted     bool
}

// marker is the bucket's half of the binding.
type marker struct {
	ID       string            `json:"id"`
	SystemID string            `json:"system_identifier,omitempty"`
	Database string            `json:"database,omitempty"`
	identity refstore.Identity // filled from the two above
}

// Bind links objs to refs's database: the operator's one-time act
// (gsadmin storage bind). It makes whichever half is missing so the two
// hold one id and this database's identity, and refuses what it must not
// decide alone:
//
//   - The marker and the row agree, with this database's identity:
//     linked already; nothing is written.
//   - Different ids: ErrBindingMismatch, nothing written.
//   - One id, but the marker or the row names another database or none,
//     or a marker and no row: ErrMarkerExists, nothing written, unless
//     opts.Adopt names the marker's id. Then the row is made or given
//     this database's identity, and the marker rewritten with it. That
//     is what a copy of a database or one pointed at the wrong bucket
//     looks like, so it takes the operator typing the id back.
//   - A row and no marker: the marker is written with the row's id.
//   - Neither: a fresh id, the row, then the marker.
//
// Writing a marker into a bucket whose repos/ holds a file this database
// never recorded needs opts.Force: one probe for the first key, never a
// listing, and that key looked up in the rows (a server copies repos in
// before anyone binds, so its own files are expected there). The marker
// is written write-once, so two binds at once agree.
func Bind(ctx context.Context, refs *refstore.Store, objs objstore.Store, opts BindOptions) (BindResult, error) {
	m, err := readMarker(ctx, objs)
	if err != nil {
		return BindResult{}, err
	}
	row, err := refs.Binding(ctx)
	if err != nil {
		return BindResult{}, err
	}
	live, err := refs.LiveIdentity(ctx)
	if err != nil {
		return BindResult{}, err
	}
	res := BindResult{Identity: live}
	switch {
	case m.ID != "" && row.ID != "" && m.ID != row.ID:
		return BindResult{}, fmt.Errorf("%w: the bucket's marker says %s, the database %s", ErrBindingMismatch, m.ID, row.ID)
	case m.ID != "" && row.ID == m.ID && m.identity == live && row.Identity == live:
		res.ID = row.ID
		return res, nil
	case m.ID != "":
		if opts.Adopt != m.ID {
			why := "this database has no binding"
			if row.ID != "" {
				why = fmt.Sprintf("the marker names database %s and the row %s; this database is %s", identityOr(m.identity), identityOr(row.Identity), live)
			}
			if opts.Adopt != "" {
				return BindResult{}, fmt.Errorf("%w: the bucket's marker says %s, not %s (%s)", ErrMarkerExists, m.ID, opts.Adopt, why)
			}
			return BindResult{}, fmt.Errorf("%w: the bucket's marker says %s and %s", ErrMarkerExists, m.ID, why)
		}
		if row.ID == "" {
			if row, err = refs.CreateBinding(ctx, refstore.Binding{ID: m.ID, Identity: live}); err != nil {
				return BindResult{}, err
			}
			res.CreatedRow = true
		} else if err := refs.SetBindingIdentity(ctx, row.ID, live); err != nil {
			return BindResult{}, err
		}
		if err := writeMarker(ctx, objs, marker{ID: m.ID, SystemID: live.SystemID, Database: live.Database}, true); err != nil {
			return BindResult{}, err
		}
		res.ID, res.WroteMarker, res.Adopted = m.ID, true, true
	default:
		// No marker: a fresh link, which belongs in an empty bucket.
		if !opts.Force {
			first, used, err := objs.First(ctx, "repos/")
			if err != nil {
				return BindResult{}, fmt.Errorf("repocache: bind: %w", err)
			}
			if used {
				known := false
				if repo, file, ok := parsePackKey(first.Key); ok {
					if known, err = refs.FileKnown(ctx, repo, file); err != nil {
						return BindResult{}, err
					}
				}
				if !known {
					return BindResult{}, fmt.Errorf("%w: repos/ holds %s, which no row of this database names; check this is the bucket meant for this database, then bind with --force", ErrBucketNotEmpty, first.Key)
				}
			}
		}
		switch {
		case row.ID == "":
			var b [16]byte
			if _, err := rand.Read(b[:]); err != nil {
				return BindResult{}, err
			}
			if row, err = refs.CreateBinding(ctx, refstore.Binding{ID: hex.EncodeToString(b[:]), Identity: live}); err != nil {
				return BindResult{}, err
			}
			res.CreatedRow = true
		case row.Identity != live:
			if opts.Adopt != row.ID {
				return BindResult{}, fmt.Errorf("%w: the database's binding %s names database %s; this database is %s", ErrMarkerExists, row.ID, identityOr(row.Identity), live)
			}
			if err := refs.SetBindingIdentity(ctx, row.ID, live); err != nil {
				return BindResult{}, err
			}
			res.Adopted = true
		}
		if err := writeMarker(ctx, objs, marker{ID: row.ID, SystemID: live.SystemID, Database: live.Database}, false); err != nil {
			return BindResult{}, err
		}
		res.ID, res.WroteMarker = row.ID, true
	}
	// Whoever wrote each half, they must now agree.
	return res, VerifyBinding(ctx, refs, objs)
}

// BindNew links a new install's pair: a folder store with no marker and
// nothing under repos/, and a database with no binding. It reports
// whether it linked them. A database already bound over a folder with no
// marker is ErrMarkerMissing: that folder is not the database's. Any
// other pair it leaves as it is, for CheckLink and the operator: a folder
// that holds files, or a marker this database has no row for, which is
// what a wrong pairing or a restore looks like.
//
// The storage core runs it at start over a folder store
// (GITSTACK_OBJSTORE=file://, a self-host's), so a fresh compose setup
// is linked with no command; a bucket is still linked by hand.
func BindNew(ctx context.Context, refs *refstore.Store, objs objstore.Store) (bool, error) {
	m, err := readMarker(ctx, objs)
	if err != nil || m.ID != "" {
		return false, err
	}
	row, err := refs.Binding(ctx)
	if err != nil {
		return false, err
	}
	if row.ID != "" {
		return false, fmt.Errorf("%w (link %s): put back the folder from the same backup as the database, or fix GITSTACK_OBJSTORE; "+
			"only if this folder is meant to be the database's, link it with gitstack-server storage bind", ErrMarkerMissing, row.ID)
	}
	if _, used, err := objs.First(ctx, "repos/"); err != nil || used {
		return false, err
	}
	if _, err := Bind(ctx, refs, objs, BindOptions{}); err != nil {
		return false, err
	}
	return true, nil
}

// CheckLink is the storage core's check at start, by the marker's exact
// name: nil and linked when the marker and the row agree and name this
// database; nil and not linked when the bucket has no marker yet, or the
// marker and the row are from before identities were recorded (the core
// starts, and every delete is refused until gsadmin storage bind);
// ErrBindingMismatch or ErrBucketInUse when the marker names another
// database, or this database is a copy of the one it names, which stops
// the core from starting, so it neither deletes from that bucket nor
// uploads into it.
func CheckLink(ctx context.Context, refs *refstore.Store, objs objstore.Store) (linked bool, err error) {
	m, err := readMarker(ctx, objs)
	if err != nil {
		return false, err
	}
	if m.ID == "" {
		return false, nil
	}
	row, err := refs.Binding(ctx)
	if err != nil {
		return false, err
	}
	switch {
	case row.ID == "":
		return false, fmt.Errorf("%w: the bucket's marker says %s and this database has no binding; if this database should own the bucket, run gsadmin storage bind --adopt", ErrBucketInUse, m.ID)
	case m.ID != row.ID:
		return false, fmt.Errorf("%w: the bucket's marker says %s, the database %s", ErrBindingMismatch, m.ID, row.ID)
	}
	err = VerifyBinding(ctx, refs, objs)
	switch {
	case errors.Is(err, ErrUnbound):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// VerifyBinding checks that objs's marker, refs's binding row and the
// database refs is connected to all name one binding. Every deleting job
// calls it before it deletes anything.
func VerifyBinding(ctx context.Context, refs *refstore.Store, objs objstore.Store) error {
	m, err := readMarker(ctx, objs)
	if err != nil {
		return err
	}
	row, err := refs.Binding(ctx)
	if err != nil {
		return err
	}
	switch {
	case m.ID == "" || row.ID == "":
		return fmt.Errorf("%w: marker %q, database %q", ErrUnbound, m.ID, row.ID)
	case m.ID != row.ID:
		return fmt.Errorf("%w: the bucket's marker says %s, the database %s", ErrBindingMismatch, m.ID, row.ID)
	case m.identity.Empty() || row.Identity.Empty():
		return fmt.Errorf("%w: the link %s predates database identities; record this database's with gsadmin storage bind --adopt", ErrUnbound, m.ID)
	}
	live, err := refs.LiveIdentity(ctx)
	if err != nil {
		return err
	}
	if m.identity != live || row.Identity != live {
		return fmt.Errorf("%w: the link %s names database %s (marker) and %s (row); this database is %s: a copy of the linked database?",
			ErrBindingMismatch, m.ID, m.identity, row.Identity, live)
	}
	return nil
}

// identityOr is id, or "none" for an identity never recorded.
func identityOr(id refstore.Identity) string {
	if id.Empty() {
		return "none (recorded before identities)"
	}
	return id.String()
}

// MarkerID is the id the bucket's marker holds, "" when it has none: the
// id an operator adopts (BindOptions.Adopt).
func MarkerID(ctx context.Context, objs objstore.Store) (string, error) {
	m, err := readMarker(ctx, objs)
	return m.ID, err
}

// readMarker returns the bucket's marker; ID "" when it has none. A
// marker from before identities is the bare id.
func readMarker(ctx context.Context, objs objstore.Store) (marker, error) {
	rc, err := objs.Get(ctx, BindingKey)
	if errors.Is(err, objstore.ErrNotFound) {
		return marker{}, nil
	}
	if err != nil {
		return marker{}, fmt.Errorf("repocache: binding marker: %w", err)
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 4096))
	if err != nil {
		return marker{}, fmt.Errorf("repocache: binding marker: %w", err)
	}
	text := strings.TrimSpace(string(b))
	var m marker
	if strings.HasPrefix(text, "{") {
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			return marker{}, fmt.Errorf("%w: the marker is not readable: %v", ErrBindingMismatch, err)
		}
	} else {
		m.ID = text
	}
	if m.ID == "" {
		return marker{}, fmt.Errorf("%w: the marker is empty", ErrBindingMismatch)
	}
	m.identity = refstore.Identity{SystemID: m.SystemID, Database: m.Database}
	return m, nil
}

// writeMarker puts m as the bucket's marker, write-once. With replace, an
// existing marker is deleted first: an adopt rewriting it with this
// database's identity.
func writeMarker(ctx context.Context, objs objstore.Store, m marker, replace bool) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if replace {
		if err := objs.Delete(ctx, BindingKey); err != nil {
			return fmt.Errorf("repocache: bind: %w", err)
		}
	}
	err = objs.Put(ctx, BindingKey, bytes.NewReader(body), int64(len(body)), objstore.SumOf(body))
	if err != nil && !errors.Is(err, objstore.ErrExists) {
		return fmt.Errorf("repocache: bind: %w", err)
	}
	return nil
}
