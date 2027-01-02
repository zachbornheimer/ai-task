package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ProvisionStore records which attempt workspaces this host set up. The board
// may serve several hosts, and a path that is missing here says nothing about a
// workspace another host created, so only a recorded one can be found removed.
// One file per task: the newest attempt replaces the record.
type ProvisionStore struct{ Dir string }

// Record notes that this host set up path for attempt seq of taskID.
func (s ProvisionStore) Record(taskID string, seq int, path string) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.Dir, taskID), provision(seq, path), 0o600)
}

// Has reports whether this host set up path for attempt seq of taskID.
func (s ProvisionStore) Has(taskID string, seq int, path string) bool {
	b, err := os.ReadFile(filepath.Join(s.Dir, taskID))
	return err == nil && string(b) == string(provision(seq, path))
}

func provision(seq int, path string) []byte { return fmt.Appendf(nil, "%d\n%s\n", seq, path) }

// Missing reports that nothing exists at path. Any other stat failure is not
// proof of removal.
func Missing(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// Removed reports whether the worktree of branch recorded at path was removed:
// nothing is there and Git has the branch checked out in no other directory
// that exists (a moved worktree is not removed).
func (m Manager) Removed(ctx context.Context, branch, path string) bool {
	if !Missing(path) {
		return false
	}
	at, err := m.worktreeFor(ctx, branch)
	return err == nil && (at == "" || Missing(at))
}
