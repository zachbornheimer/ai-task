package sqlite

import (
	"regexp"
	"strings"
	"sync"
)

// writtenTableRe matches the leading write verb of a statement and captures
// the table it changes. Queries are written with explicit table names
// (INSERT INTO, UPDATE, DELETE FROM); a read or an unrecognized statement
// names nothing.
var writtenTableRe = regexp.MustCompile(`(?is)^\s*(?:INSERT\s+(?:OR\s+[A-Za-z]+\s+)?INTO|UPDATE|DELETE\s+FROM)\s+"?([A-Za-z_][A-Za-z0-9_]*)"?`)

// tableRecorder collects the business tables a transaction writes, so a
// read replica knows which tables to copy. It is only attached to write
// transactions.
type tableRecorder struct {
	mu      sync.Mutex
	tables  map[string]struct{}
	deleted bool
}

func newTableRecorder() *tableRecorder {
	return &tableRecorder{tables: make(map[string]struct{})}
}

// observe records the table a statement writes when that table is one this
// package replicates, and whether the transaction deleted any row. A nil
// recorder ignores the statement.
func (r *tableRecorder) observe(query string) {
	if r == nil {
		return
	}
	m := writtenTableRe.FindStringSubmatch(query)
	if len(m) < 2 || !replicatedTable(m[1]) {
		return
	}
	r.mu.Lock()
	r.tables[m[1]] = struct{}{}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "DELETE") {
		r.deleted = true
	}
	r.mu.Unlock()
}

// removed reports whether the transaction deleted rows from a replicated
// table. A replica cannot apply a delete by upserting, so it re-primes
// instead.
func (r *tableRecorder) removed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleted
}

// written lists the recorded tables in sync order (parents before
// children), so a replica applies them without violating a foreign key.
func (r *tableRecorder) written() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.tables))
	for _, t := range syncTables {
		if _, ok := r.tables[t.name]; ok {
			out = append(out, t.name)
		}
	}
	return out
}

// replicatedTable reports whether name is a business table the sync
// machinery copies.
func replicatedTable(name string) bool {
	for _, t := range syncTables {
		if t.name == name {
			return true
		}
	}
	return false
}
