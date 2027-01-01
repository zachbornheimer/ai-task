// Package stmtcount wraps the SQLite driver so a test can count and
// classify every statement and transaction a store issues. Round trips are
// the cost that matters on a remote board, and they are invisible on a
// local file; a test that counts them keeps that cost from regressing
// without needing a network.
package stmtcount

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
)

// Statement is one statement the driver ran, with how many rows it returned
// and the payload bytes those rows carried. A remote store pays for both.
type Statement struct {
	Query string
	Rows  int
	Bytes int64
}

// Counter records what a counting driver saw. It is safe for concurrent use.
type Counter struct {
	mu         sync.Mutex
	statements []Statement
	begins     int
	writeBegin int
}

// Reset forgets everything counted so far.
func (c *Counter) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statements, c.begins, c.writeBegin = nil, 0, 0
}

// Statements is how many statements ran (queries and execs).
func (c *Counter) Statements() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.statements)
}

// Transactions is how many transactions began.
func (c *Counter) Transactions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.begins
}

// WriteTransactions is how many transactions began that were not read-only.
func (c *Counter) WriteTransactions() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writeBegin
}

// Writes returns the statements that change data or schema: anything that
// does not start with SELECT, WITH, PRAGMA or EXPLAIN.
func (c *Counter) Writes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, s := range c.statements {
		if !isRead(s.Query) {
			out = append(out, s.Query)
		}
	}
	return out
}

// Details returns a copy of every counted statement with its returned rows
// and payload bytes.
func (c *Counter) Details() []Statement {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Statement, len(c.statements))
	copy(out, c.statements)
	return out
}

// Rows is how many rows every counted query returned.
func (c *Counter) Rows() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for i := range c.statements {
		n += c.statements[i].Rows
	}
	return n
}

// Bytes is the payload size of every row every counted query returned.
func (c *Counter) Bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var n int64
	for i := range c.statements {
		n += c.statements[i].Bytes
	}
	return n
}

func isRead(stmt string) bool {
	word := strings.ToUpper(strings.Fields(strings.TrimSpace(stmt) + " ")[0])
	switch word {
	case "SELECT", "WITH", "PRAGMA", "EXPLAIN":
		return true
	}
	return false
}

// statement appends one statement and returns its index so its returned
// rows can be accounted against it.
func (c *Counter) statement(q string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statements = append(c.statements, Statement{Query: q})
	return len(c.statements) - 1
}

func (c *Counter) row(idx int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx >= 0 && idx < len(c.statements) {
		c.statements[idx].Rows++
		c.statements[idx].Bytes += bytes
	}
}

func (c *Counter) begin(readOnly bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.begins++
	if !readOnly {
		c.writeBegin++
	}
}

var registrations atomic.Int64

// Register installs a driver that wraps the SQLite driver and reports to the
// returned Counter, and returns the name to open a store with. The name
// carries a process-wide sequence number, so registering again (a test run
// with -count=2) never collides: database/sql panics on a repeated name.
func Register(prefix string) (name string, counter *Counter) {
	name = fmt.Sprintf("%s-%d", prefix, registrations.Add(1))
	counter = &Counter{}
	sql.Register(name, &countingDriver{counter: counter})
	return name, counter
}

type countingDriver struct {
	counter *Counter
}

func (d *countingDriver) Open(dsn string) (driver.Conn, error) {
	db, err := sql.Open("sqlite", "")
	if err != nil {
		return nil, err
	}
	inner := db.Driver()
	_ = db.Close()
	conn, err := inner.Open(dsn)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, counter: d.counter}, nil
}

type countingConn struct {
	driver.Conn
	counter *Counter
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.counter.begin(opts.ReadOnly)
	b, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, errors.New("stmtcount: the wrapped driver does not implement driver.ConnBeginTx")
	}
	return b.BeginTx(ctx, opts)
}

func (c *countingConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.counter.statement(q)
	e, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	return e.ExecContext(ctx, q, args)
}

func (c *countingConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	idx := c.counter.statement(q)
	qr, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := qr.QueryContext(ctx, q, args)
	if err != nil {
		return nil, err
	}
	return &countingRows{Rows: rows, counter: c.counter, idx: idx}, nil
}

func (c *countingConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, q)
	}
	return c.Prepare(q)
}

// countingRows accounts each returned row and its payload bytes to the
// statement that produced it. The byte count sums the lengths of the
// variable-width values a row carries (text and blobs); fixed-width
// numbers are a constant per column and not what drives egress.
type countingRows struct {
	driver.Rows
	counter *Counter
	idx     int
}

func (r *countingRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	if err != nil {
		return err
	}
	var size int64
	for _, v := range dest {
		switch x := v.(type) {
		case string:
			size += int64(len(x))
		case []byte:
			size += int64(len(x))
		}
	}
	r.counter.row(r.idx, size)
	return nil
}
