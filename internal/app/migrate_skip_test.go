package app_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
)

// TestOpenSkipsMigrationWriteWhenCurrent: opening a database whose ledger
// already records exactly the embedded migration set issues one read-only
// statement, so a CLI call pays no CREATE and no write transaction just to
// learn the schema is current.
func TestOpenSkipsMigrationWriteWhenCurrent(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at.db")
	e, err := app.Open(ctx, app.Config{Path: path, Now: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	var statements []string
	sqlite.SetStatementObserver(func(q string) { statements = append(statements, q) })
	t.Cleanup(func() { sqlite.SetStatementObserver(nil) })
	e2, err := app.Open(ctx, app.Config{Path: path, Now: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e2.Close() })

	if len(statements) != 1 {
		t.Fatalf("opening a current database issued %d statements, want exactly 1: %q", len(statements), statements)
	}
	q := strings.ToUpper(statements[0])
	for _, write := range []string{"CREATE", "INSERT", "UPDATE", "DELETE", "BEGIN", "COMMIT"} {
		if strings.Contains(q, write) {
			t.Fatalf("the one statement must be a read, got %q", statements[0])
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(q), "SELECT") {
		t.Fatalf("the one statement must be a SELECT, got %q", statements[0])
	}
}
