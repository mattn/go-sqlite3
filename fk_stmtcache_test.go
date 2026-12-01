package sqlite3

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestStmtCacheSkipsWriteStatements verifies that, with the statement cache
// enabled, only read-only statements are retained in the cache. SQLite compiles
// foreign-key enforcement into a write statement at prepare time using the
// foreign_keys / defer_foreign_keys settings then in force, and does not
// re-evaluate them when those settings change later. Reusing a cached write
// statement could therefore skip a foreign key check, so write statements must
// not be cached.
func TestStmtCacheSkipsWriteStatements(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cachetest.db")
	db, err := sql.Open("sqlite3", dbPath+"?_stmt_cache_size=16")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Pin to a single connection so the cache and schema are deterministic.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, v INTEGER)"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Bind an argument so the statement goes through prepareWithCache rather
	// than the no-arg exec fast path.
	if _, err := conn.ExecContext(ctx, "INSERT INTO t(v) VALUES(?)", 1); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.QueryContext(ctx, "SELECT v FROM t WHERE id > ?", 0)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	var writeCached, readCached bool
	if err := conn.Raw(func(dc any) error {
		sc, ok := dc.(*SQLiteConn)
		if !ok {
			t.Fatalf("unexpected driver conn %T", dc)
		}
		for _, s := range sc.stmtCache {
			switch s.cacheKey {
			case "INSERT INTO t(v) VALUES(?)":
				writeCached = true
			case "SELECT v FROM t WHERE id > ?":
				readCached = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if writeCached {
		t.Error("write statement was cached; only read-only statements may be cached")
	}
	if !readCached {
		t.Error("read-only statement was not cached")
	}
}