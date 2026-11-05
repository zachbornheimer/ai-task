package sqlite

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
)

// Replica is a read replica: one authoritative primary store and one local
// read copy of it. Reads default to the local copy; writes always go to the
// primary and are then applied to the local copy (write-through). A read
// that must see authoritative state calls ReadPrimary.
//
// Readiness is a marker file beside the local database. The marker is
// absent until the first full copy (Prime) succeeds, and is removed again
// when a write-through fails, so a read on a not-ready replica primes it
// once and otherwise falls back to the primary. The marker lives on disk,
// not in the database, so readiness survives processes and needs no schema
// change.
type Replica struct {
	primary *Store
	local   *Store
	marker  string

	mu sync.Mutex
}

// NewReplica pairs an authoritative primary with a local read copy. A nil
// local, or one that names the same database as the primary, degrades to
// the primary alone.
func NewReplica(primary, local *Store) *Replica {
	r := &Replica{primary: primary}
	if local != nil && local.Path() != primary.Path() {
		r.local = local
		r.marker = local.Path() + ".replica-ready"
	}
	return r
}

// Path reports the primary's path.
func (r *Replica) Path() string { return r.primary.Path() }

// IsPostgres reports whether the primary is a remote PostgreSQL database.
func (r *Replica) IsPostgres() bool { return r.primary.IsPostgres() }

// Close releases both stores.
func (r *Replica) Close() error {
	if r.local != nil {
		return errors.Join(r.primary.Close(), r.local.Close())
	}
	return r.primary.Close()
}

// Read serves a hot read: from the local replica when it is ready, priming
// it once when it is not, and from the primary when the replica cannot
// serve.
func (r *Replica) Read(ctx context.Context, fn func(*Tx) error) error {
	if r.local == nil {
		return r.primary.Read(ctx, fn)
	}
	if !r.ready() {
		if err := r.Prime(ctx); err != nil {
			return r.primary.Read(ctx, fn)
		}
	}
	return r.local.Read(ctx, fn)
}

// ReadPrimary serves an authoritative read: it always uses the primary and
// never the replica.
func (r *Replica) ReadPrimary(ctx context.Context, fn func(*Tx) error) error {
	return r.primary.Read(ctx, fn)
}

// Write applies fn to the primary and, on success, copies the tables it
// wrote into the local replica. The caller sees the primary's result; a
// failed write-through, or one that deleted rows (which an upsert cannot
// express), never fails the write. It invalidates the replica instead
// (Stale reports true) so later reads bypass it and re-prime it.
func (r *Replica) Write(ctx context.Context, fn func(*Tx) error) error {
	tables, deleted, err := r.primary.WriteTracking(ctx, fn)
	if err != nil {
		return err
	}
	if r.local == nil {
		return nil
	}
	if deleted || SyncTables(ctx, r.primary, r.local, tables) != nil {
		r.invalidate()
	}
	return nil
}

// Stale reports whether the replica cannot be served: it has no local copy,
// or its readiness marker is absent.
func (r *Replica) Stale() bool {
	return r.local == nil || !r.ready()
}

// Prime rebuilds the local replica from the primary and marks it ready: the
// business tables are cleared and refilled, so a replica never keeps a row
// the primary has removed. It is safe to call repeatedly; a ready replica
// is left untouched.
func (r *Replica) Prime(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.local == nil || r.ready() {
		return nil
	}
	if err := clearReplica(ctx, r.local); err != nil {
		return err
	}
	if _, err := Sync(ctx, r.primary, r.local, false); err != nil {
		return err
	}
	return r.markReady()
}

// clearReplica empties every business table of a replica, children before
// parents so no foreign key is left dangling.
func clearReplica(ctx context.Context, local *Store) error {
	return local.Write(ctx, func(tx *Tx) error {
		for i := range slices.Backward(syncTables) {
			name := syncTables[i].name
			if _, err := tx.tx.ExecContext(ctx, `DELETE FROM `+name); err != nil {
				return wrapInternal(err, "clear "+name)
			}
		}
		return nil
	})
}

func (r *Replica) ready() bool {
	if r.marker == "" {
		return false
	}
	_, err := os.Stat(r.marker)
	return err == nil
}

func (r *Replica) markReady() error {
	f, err := os.OpenFile(r.marker, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

func (r *Replica) invalidate() {
	if r.marker == "" {
		return
	}
	_ = os.Remove(r.marker)
}
