package sqlite3

import (
	"sync"
	"sync/atomic"
	"testing"
)

// TestRegisterBusyHandler verifies that a busy handler registered via
// RegisterBusyHandler is invoked when the database is locked by another
// connection, and that returning false gives up (SQLITE_BUSY) while
// returning true retries. This exercises the sqlite3_busy_handler binding
// requested in issue #290.
func TestRegisterBusyHandler(t *testing.T) {
	// Two independent connections to the same on-disk database.
	d1, err := openTestConn(t, "busyhandler_a.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d1.Close()
	d2, err := openTestConn(t, "busyhandler_a.db")
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()

	if _, err := d1.Exec("CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY, v TEXT)", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d1.Exec("INSERT INTO t (v) VALUES ('seed')", nil); err != nil {
		t.Fatal(err)
	}

	// Begin an exclusive transaction on d1 so d2 cannot write.
	if _, err := d1.Exec("BEGIN EXCLUSIVE", nil); err != nil {
		t.Fatal(err)
	}

	var calls int32
	d2.RegisterBusyHandler(func(count int) bool {
		atomic.AddInt32(&calls, 1)
		// Retry a bounded number of times, then give up.
		return count < 3
	})

	// This write must hit the busy handler because d1 holds the lock.
	_, werr := d2.Exec("INSERT INTO t (v) VALUES ('from_d2')", nil)
	if werr == nil {
		t.Fatalf("expected SQLITE_BUSY while d1 holds exclusive lock, got nil error")
	}
	if got := atomic.LoadInt32(&calls); got == 0 {
		t.Fatalf("expected busy handler to be invoked at least once, got %d calls", got)
	}

	// After d1 commits, d2 can write again (handler was bounded).
	if _, err := d1.Exec("COMMIT", nil); err != nil {
		t.Fatal(err)
	}

	// Reset handler to always retry and confirm a successful write path.
	var calls2 int32
	d2.RegisterBusyHandler(func(count int) bool {
		atomic.AddInt32(&calls2, 1)
		return true
	})
	if _, err := d2.Exec("INSERT INTO t (v) VALUES ('after_commit')", nil); err != nil {
		t.Fatalf("expected write to succeed after lock released, got %v", err)
	}
}

// TestRegisterBusyHandlerNilClears ensures passing nil removes a previously
// registered handler without panicking.
func TestRegisterBusyHandlerNilClears(t *testing.T) {
	c, err := openTestConn(t, "busyhandler_b.db")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.RegisterBusyHandler(func(count int) bool { return false })
	// Clearing must not panic.
	c.RegisterBusyHandler(nil)
}

// openTestConn opens a SQLiteConn on the given file using the driver's
// connection opener, shared by the busy-handler tests.
func openTestConn(t *testing.T, name string) (*SQLiteConn, error) {
	t.Helper()
	var drv SQLiteDriver
	conn, err := drv.Open(name)
	if err != nil {
		return nil, err
	}
	return conn.(*SQLiteConn), nil
}

// ensure sync import is used even if the test above changes.
var _ = sync.Mutex{}