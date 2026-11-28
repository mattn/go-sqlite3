// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo
// +build cgo

package sqlite3

import (
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// openAttachAuthorizerConn opens the database at path, and closes it when
// the test completes. The attach authorizer is not registered.
func openAttachAuthorizerConn(t *testing.T, path string) *SQLiteConn {
	t.Helper()
	conn, err := (&SQLiteDriver{}).Open(path)
	if err != nil {
		t.Fatalf("failed to open database: %s", err)
	}
	c := conn.(*SQLiteConn)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("failed to close database: %s", err)
		}
	})
	return c
}

func mustRegisterAttachAuthorizer(t *testing.T, c *SQLiteConn) {
	t.Helper()
	if err := c.RegisterAttachAuthorizer(); err != nil {
		t.Fatalf("failed to register attach authorizer: %s", err)
	}
}

func mustExec(t *testing.T, c *SQLiteConn, query string, args ...driver.Value) {
	t.Helper()
	if _, err := c.Exec(query, args); err != nil {
		t.Fatalf("failed to execute %q: %s", query, err)
	}
}

func mustBeDenied(t *testing.T, c *SQLiteConn, query string, args ...driver.Value) {
	t.Helper()
	_, err := c.Exec(query, args)
	if err == nil {
		t.Fatalf("expected %q to be denied, but it succeeded", query)
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("expected %q to fail with ErrAuth, got: %s", query, err)
	}
}

// attachedDatabases returns the names of the databases on the connection.
func attachedDatabases(t *testing.T, c *SQLiteConn) []string {
	t.Helper()
	rows, err := c.Query("SELECT name FROM pragma_database_list ORDER BY seq", nil)
	if err != nil {
		t.Fatalf("failed to list databases: %s", err)
	}
	defer rows.Close()
	var names []string
	values := make([]driver.Value, 1)
	for rows.Next(values) == nil {
		names = append(names, values[0].(string))
	}
	return names
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist, stat returned: %v", path, err)
	}
}

func TestAttachAuthorizer_DeniesAttach(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.db")
	c := openAttachAuthorizerConn(t, filepath.Join(dir, "main.db"))
	mustRegisterAttachAuthorizer(t, c)

	for _, tt := range []struct {
		name  string
		query string
		args  []driver.Value
	}{
		{"file", "ATTACH DATABASE '" + other + "' AS other", nil},
		{"file without DATABASE keyword", "ATTACH '" + other + "' AS other", nil},
		{"file URI", "ATTACH DATABASE 'file:" + other + "' AS other", nil},
		{"lower case", "attach database '" + other + "' as other", nil},
		{"memory", "ATTACH DATABASE ':memory:' AS other", nil},
		{"memory URI", "ATTACH DATABASE 'file::memory:' AS other", nil},
		{"single space", "ATTACH DATABASE ' ' AS other", nil},
		// The filename is not a string literal in any of the following, so
		// SQLite passes NULL to the authorizer.
		{"bound parameter", "ATTACH DATABASE ? AS other", []driver.Value{other}},
		{"bound empty parameter", "ATTACH DATABASE ? AS other", []driver.Value{""}},
		{"expression", "ATTACH DATABASE '" + other + "' || '' AS other", nil},
		{"empty expression", "ATTACH DATABASE '' || '' AS other", nil},
		{"NULL", "ATTACH DATABASE NULL AS other", nil},
		{"identifier", "ATTACH DATABASE other AS other", nil},
		{"double quoted", `ATTACH DATABASE "` + other + `" AS other`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mustBeDenied(t, c, tt.query, tt.args...)
			if got := attachedDatabases(t, c); len(got) != 1 || got[0] != "main" {
				t.Fatalf("expected only the main database, got %v", got)
			}
			mustNotExist(t, other)
		})
	}
}

func TestAttachAuthorizer_AllowsEmptyFilename(t *testing.T) {
	c := openAttachAuthorizerConn(t, ":memory:")
	mustRegisterAttachAuthorizer(t, c)

	mustExec(t, c, "ATTACH DATABASE '' AS scratch")
	mustExec(t, c, "CREATE TABLE scratch.foo (id INTEGER PRIMARY KEY)")
	mustExec(t, c, "INSERT INTO scratch.foo VALUES (1)")
	if got := attachedDatabases(t, c); len(got) != 2 || got[1] != "scratch" {
		t.Fatalf("expected the scratch database to be attached, got %v", got)
	}
	mustExec(t, c, "DETACH DATABASE scratch")
}

func TestAttachAuthorizer_AllowsOtherStatements(t *testing.T) {
	c := openAttachAuthorizerConn(t, filepath.Join(t.TempDir(), "main.db"))
	mustRegisterAttachAuthorizer(t, c)

	for _, query := range []string{
		"PRAGMA journal_mode=WAL",
		"CREATE TABLE foo (id INTEGER PRIMARY KEY, name TEXT)",
		"CREATE INDEX foo_name ON foo (name)",
		"CREATE VIEW foo_view AS SELECT name FROM foo",
		"CREATE TABLE bar (id INTEGER PRIMARY KEY)",
		"CREATE TEMP TABLE baz (id INTEGER PRIMARY KEY)",
		"CREATE TRIGGER foo_trigger AFTER INSERT ON foo BEGIN INSERT INTO bar VALUES (new.id); END",
		"INSERT INTO foo VALUES (1, 'fiona')",
		"UPDATE foo SET name = 'declan' WHERE id = 1",
		"SELECT * FROM foo_view",
		"BEGIN",
		"DELETE FROM foo",
		"COMMIT",
		"ALTER TABLE foo ADD COLUMN age INTEGER",
		"ANALYZE",
		"REINDEX",
		"DROP TABLE foo",
		"VACUUM",
	} {
		mustExec(t, c, query)
	}
}

// VACUUM INTO attaches its target file internally, so it is denied too.
func TestAttachAuthorizer_DeniesVacuumInto(t *testing.T) {
	dir := t.TempDir()
	c := openAttachAuthorizerConn(t, filepath.Join(dir, "main.db"))
	mustExec(t, c, "CREATE TABLE foo (id INTEGER PRIMARY KEY)")

	before := filepath.Join(dir, "before.db")
	mustExec(t, c, "VACUUM INTO '"+before+"'")
	if _, err := os.Stat(before); err != nil {
		t.Fatalf("expected VACUUM INTO to create %s: %s", before, err)
	}

	mustRegisterAttachAuthorizer(t, c)
	after := filepath.Join(dir, "after.db")
	mustBeDenied(t, c, "VACUUM INTO '"+after+"'")
	mustNotExist(t, after)
}

// A database attached before the authorizer is registered remains attached
// and usable, and can be detached.
func TestAttachAuthorizer_ExistingAttachments(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.db")
	c := openAttachAuthorizerConn(t, filepath.Join(dir, "main.db"))

	mustExec(t, c, "ATTACH DATABASE '"+other+"' AS other")
	mustRegisterAttachAuthorizer(t, c)
	mustExec(t, c, "CREATE TABLE other.foo (id INTEGER PRIMARY KEY)")
	mustExec(t, c, "INSERT INTO other.foo VALUES (1)")
	mustExec(t, c, "DETACH DATABASE other")
	mustBeDenied(t, c, "ATTACH DATABASE '"+other+"' AS other")
}

// Statements prepared, or cached, before the authorizer is registered are
// subject to it once it is.
func TestAttachAuthorizer_ExistingStatements(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.db")
	attach := "ATTACH DATABASE '" + other + "' AS other"

	t.Run("prepared", func(t *testing.T) {
		c := openAttachAuthorizerConn(t, filepath.Join(dir, "prepared.db"))
		stmt, err := c.Prepare(attach)
		if err != nil {
			t.Fatalf("failed to prepare statement: %s", err)
		}
		defer stmt.Close()
		mustRegisterAttachAuthorizer(t, c)
		if _, err := stmt.Exec(nil); !errors.Is(err, ErrAuth) {
			t.Fatalf("expected prepared ATTACH to fail with ErrAuth, got: %v", err)
		}
	})

	t.Run("cached", func(t *testing.T) {
		c := openAttachAuthorizerConn(t, "file:"+filepath.Join(dir, "cached.db")+"?_stmt_cache_size=8")
		mustExec(t, c, attach)
		mustExec(t, c, "DETACH DATABASE other")
		mustRegisterAttachAuthorizer(t, c)
		mustBeDenied(t, c, attach)
	})
}

// A connection has a single authorizer, so the attach authorizer and one set
// by RegisterAuthorizer replace each other.
func TestAttachAuthorizer_ReplacesAndIsReplaced(t *testing.T) {
	countHandles := func(c *SQLiteConn) int {
		n := 0
		handleVals.Range(func(_, value any) bool {
			if value.(handleVal).db == c {
				n++
			}
			return true
		})
		return n
	}

	c := openAttachAuthorizerConn(t, ":memory:")
	baseline := countHandles(c)
	attach := "ATTACH DATABASE ':memory:' AS other"
	detach := "DETACH DATABASE other"

	calls := 0
	c.RegisterAuthorizer(func(int, string, string, string) int {
		calls++
		return SQLITE_OK
	})
	mustExec(t, c, attach)
	mustExec(t, c, detach)
	if calls == 0 {
		t.Fatal("Go authorizer was not called")
	}

	// The attach authorizer replaces the Go authorizer, releasing its handle.
	mustRegisterAttachAuthorizer(t, c)
	if got := countHandles(c); got != baseline {
		t.Fatalf("connection has %d callback handles, want %d", got, baseline)
	}
	calls = 0
	mustBeDenied(t, c, attach)
	mustExec(t, c, "SELECT 1")
	if calls != 0 {
		t.Fatal("replaced Go authorizer was called")
	}

	// Registering it again is harmless.
	mustRegisterAttachAuthorizer(t, c)
	mustBeDenied(t, c, attach)

	// A Go authorizer replaces the attach authorizer.
	c.RegisterAuthorizer(func(int, string, string, string) int {
		calls++
		return SQLITE_OK
	})
	mustExec(t, c, attach)
	mustExec(t, c, detach)
	if calls == 0 {
		t.Fatal("Go authorizer was not called")
	}

	// As does clearing the authorizer.
	mustRegisterAttachAuthorizer(t, c)
	mustBeDenied(t, c, attach)
	c.RegisterAuthorizer(nil)
	mustExec(t, c, attach)
	mustExec(t, c, detach)
}

func TestAttachAuthorizer_ClosedConn(t *testing.T) {
	conn, err := (&SQLiteDriver{}).Open(":memory:")
	if err != nil {
		t.Fatalf("failed to open database: %s", err)
	}
	c := conn.(*SQLiteConn)
	if err := c.Close(); err != nil {
		t.Fatalf("failed to close database: %s", err)
	}
	if err := c.RegisterAttachAuthorizer(); err == nil {
		t.Fatal("expected an error registering on a closed connection")
	}
}
