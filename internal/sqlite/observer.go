package sqlite

import "sync/atomic"

// statementObserver, when set, receives the SQL of every statement the store
// executes. It exists so a test can assert on how many statements a command
// issues (a listing that costs the same whether it lists 50 tasks or 500).
// Production never sets it, so the check costs one atomic load per statement.
var statementObserver atomic.Pointer[func(string)]

// SetStatementObserver installs fn to observe every statement executed
// through the store, or clears the observer when fn is nil. It is a test
// seam, not an API: nothing in production calls it, and a test that sets it
// must clear it again (t.Cleanup) and must not run in parallel with another
// test that counts statements.
func SetStatementObserver(fn func(string)) {
	if fn == nil {
		statementObserver.Store(nil)
		return
	}
	statementObserver.Store(&fn)
}

// observe reports one statement to the installed observer, if any.
func observe(query string) {
	if p := statementObserver.Load(); p != nil {
		(*p)(query)
	}
}
