// Copyright (C) 2019 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo

package sqlite3

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestStmtCacheLRUEviction verifies that when the prepared-statement cache is
// full, the least-recently-used entry is evicted to make room for a new one.
// Without eviction, the first N queries to enter the cache would squat on
// every slot forever and any subsequently-prepared query (even a hot one)
// would never benefit from caching.
func TestStmtCacheLRUEviction(t *testing.T) {
	d := SQLiteDriver{}
	conn, err := d.Open(":memory:?_stmt_cache_size=2")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	c := conn.(*SQLiteConn)
	ctx := context.Background()

	prepareAndClose := func(q string) {
		t.Helper()
		stmt, err := c.prepareWithCache(ctx, q)
		if err != nil {
			t.Fatalf("prepareWithCache(%q): %v", q, err)
		}
		if err := stmt.Close(); err != nil {
			t.Fatalf("Close(%q): %v", q, err)
		}
	}

	q1 := "SELECT 1"
	q2 := "SELECT 2"
	q3 := "SELECT 3"

	// Fill the cache with q1 and q2.
	prepareAndClose(q1)
	prepareAndClose(q2)
	if got, want := len(c.stmtCache), 2; got != want {
		t.Fatalf("after filling: len(stmtCache) = %d, want %d", got, want)
	}
	if cacheCount(c, q1) != 1 || cacheCount(c, q2) != 1 {
		t.Fatalf("after filling: expected q1 and q2 cached, got %#v", cacheKeys(c))
	}

	// Insert q3. q1 is the oldest entry and should be evicted.
	prepareAndClose(q3)
	if got, want := len(c.stmtCache), 2; got != want {
		t.Fatalf("after q3: len(stmtCache) = %d, want %d", got, want)
	}
	if cacheCount(c, q1) != 0 {
		t.Fatalf("after q3: q1 should have been evicted, cache=%#v", cacheKeys(c))
	}
	if cacheCount(c, q2) != 1 || cacheCount(c, q3) != 1 {
		t.Fatalf("after q3: expected q2 and q3 cached, got %#v", cacheKeys(c))
	}

	// Touching q2 should make q3 the oldest (the entry at index 0).
	prepareAndClose(q2)
	if len(c.stmtCache) == 0 || c.stmtCache[0].cacheKey != q3 {
		var head string
		if len(c.stmtCache) > 0 {
			head = c.stmtCache[0].cacheKey
		}
		t.Fatalf("after touching q2: expected q3 at stmtCache[0] (LRU), got %q", head)
	}

	// Insert q1 again. Now q3 should be evicted (q2 is newer).
	prepareAndClose(q1)
	if cacheCount(c, q3) != 0 {
		t.Fatalf("after reinserting q1: q3 should have been evicted, cache=%#v", cacheKeys(c))
	}
	if cacheCount(c, q1) != 1 || cacheCount(c, q2) != 1 {
		t.Fatalf("after reinserting q1: expected q1 and q2 cached, got %#v", cacheKeys(c))
	}
	if got, want := len(c.stmtCache), 2; got != want {
		t.Fatalf("after reinserting q1: len(stmtCache) = %d, want %d", got, want)
	}

	// Sanity-check: no dangling entries past len(stmtCache).
	tail := c.stmtCache[:cap(c.stmtCache)]
	for i := len(c.stmtCache); i < len(tail); i++ {
		if tail[i] != nil {
			t.Fatalf("stmtCache tail slot %d = %p, expected nil", i, tail[i])
		}
	}
}

// TestStmtCacheReuseReturnsSameHandle verifies that a cached prepare reuses
// the underlying sqlite3_stmt rather than preparing a fresh one.
func TestStmtCacheReuseReturnsSameHandle(t *testing.T) {
	d := SQLiteDriver{}
	conn, err := d.Open(":memory:?_stmt_cache_size=4")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	c := conn.(*SQLiteConn)
	if !c.stmtCacheEnabled {
		t.Skip("statement cache disabled on this SQLite runtime")
	}
	ctx := context.Background()

	const q = "SELECT 42"
	stmt1, err := c.prepareWithCache(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	h1 := stmt1.(*SQLiteStmt).s
	if err := stmt1.Close(); err != nil {
		t.Fatal(err)
	}

	stmt2, err := c.prepareWithCache(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	h2 := stmt2.(*SQLiteStmt).s
	if err := stmt2.Close(); err != nil {
		t.Fatal(err)
	}

	if h1 != h2 {
		t.Fatalf("expected cached prepare to reuse sqlite3_stmt handle, got %p vs %p", h1, h2)
	}
}

// TestStmtCacheSchemaChange verifies that a schema change does not let the
// cache hand back an expired statement whose captured column metadata still
// describes the old schema (issue #1447). Both same-connection DDL and DDL
// issued through a second database handle must invalidate the cache.
func TestStmtCacheSchemaChange(t *testing.T) {
	fn := filepath.Join(t.TempDir(), "schemachange.db")
	db, err := sql.Open("sqlite3", "file:"+fn+"?_stmt_cache_size=8")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("CREATE TABLE t (a TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO t VALUES ('x')"); err != nil {
		t.Fatal(err)
	}

	queryCols := func() []string {
		rows, err := db.Query("SELECT * FROM t")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		return cols
	}

	// Populate the cache.
	if cols := queryCols(); !reflect.DeepEqual(cols, []string{"a"}) {
		t.Fatalf("initial columns: got %v, want [a]", cols)
	}

	// Same-connection DDL.
	if _, err := db.Exec("ALTER TABLE t ADD COLUMN b TEXT"); err != nil {
		t.Fatal(err)
	}
	if cols := queryCols(); !reflect.DeepEqual(cols, []string{"a", "b"}) {
		t.Fatalf("columns after same-connection ALTER: got %v, want [a b]", cols)
	}

	// DDL through a second database handle (different connection).
	db2, err := sql.Open("sqlite3", "file:"+fn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db2.Exec("ALTER TABLE t ADD COLUMN c TEXT"); err != nil {
		db2.Close()
		t.Fatal(err)
	}
	db2.Close()
	if cols := queryCols(); !reflect.DeepEqual(cols, []string{"a", "b", "c"}) {
		t.Fatalf("columns after cross-connection ALTER: got %v, want [a b c]", cols)
	}

	// The row data must scan consistently with the new column set.
	var a string
	var b, c any
	if err := db.QueryRow("SELECT * FROM t").Scan(&a, &b, &c); err != nil {
		t.Fatal(err)
	}
	if a != "x" || b != nil || c != nil {
		t.Fatalf("row after ALTERs: got (%q, %v, %v), want (\"x\", <nil>, <nil>)", a, b, c)
	}
}

// TestStmtCacheTempSchemaChange verifies that DDL on the temp schema also
// invalidates cached statements referencing it.
func TestStmtCacheTempSchemaChange(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:?_stmt_cache_size=8")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("CREATE TEMP TABLE tt (a TEXT)"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("SELECT * FROM tt")
	if err != nil {
		t.Fatal(err)
	}
	rows.Close() // cached

	if _, err := db.Exec("ALTER TABLE tt ADD COLUMN b TEXT"); err != nil {
		t.Fatal(err)
	}
	rows, err = db.Query("SELECT * FROM tt")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(cols, want) {
		t.Fatalf("columns after temp ALTER: got %v, want %v", cols, want)
	}
}

// TestStmtCacheInTransaction verifies that DDL inside an explicit
// transaction is honored by queries later in the same transaction (the
// cache reports a miss there instead of probing the schema).
func TestStmtCacheInTransaction(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:?_stmt_cache_size=8")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := db.Exec("CREATE TABLE t (a TEXT)"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	rows.Close() // cached

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("ALTER TABLE t ADD COLUMN b TEXT"); err != nil {
		t.Fatal(err)
	}
	rows, err = tx.Query("SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	cols, err := rows.Columns()
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(cols, want) {
		t.Fatalf("columns inside transaction after ALTER: got %v, want %v", cols, want)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// After commit the next lookup probes again and must see the change.
	rows, err = db.Query("SELECT * FROM t")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err = rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(cols, want) {
		t.Fatalf("columns after commit: got %v, want %v", cols, want)
	}
}

func TestStmtCacheDeferForeignKeysDSN(t *testing.T) {
	for _, key := range []string{"_defer_fk", "_defer_foreign_keys"} {
		t.Run(key, func(t *testing.T) {
			// Seed the database before opening the connection whose first commit resets deferral.
			path := "file:" + key + "?mode=memory&cache=shared"
			seed, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer seed.Close()
			const insert = "INSERT INTO t VALUES (1, NULL), (2, 1)"
			if _, err := seed.Exec("CREATE TABLE t(id INTEGER PRIMARY KEY, p REFERENCES t(id) ON DELETE RESTRICT); " + insert); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", path+"&_stmt_cache_size=8&_fk=on&"+key+"=on")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			c, err := db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			const del = "DELETE FROM t WHERE id >= ?"
			mustExecConn(t, c, del, 0)
			mustExecConn(t, c, insert)
			if _, err := c.ExecContext(context.Background(), del, 0); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
				t.Fatalf("second DELETE error = %v, want FOREIGN KEY constraint failed", err)
			}
		})
	}
}

// TestStmtCacheForeignKeys verifies that turning the statement cache on does
// not let a write skip a foreign key check (issue #1478). SQLite compiles
// foreign_keys and defer_foreign_keys into a write statement at prepare time
// and does not always expire that statement when the setting changes.
func TestStmtCacheForeignKeys(t *testing.T) {
	for _, cache := range []int{0, 16} {
		t.Run(fmt.Sprintf("defer_foreign_keys/cache=%d", cache), func(t *testing.T) {
			c := openStmtCacheConn(t, cache)
			mustExecConn(t, c, `PRAGMA foreign_keys=ON; CREATE TABLE t(id INTEGER PRIMARY KEY, p REFERENCES t(id) ON DELETE RESTRICT)`)
			mustExecConn(t, c, `INSERT INTO t VALUES (1, NULL), (2, 1)`)
			mustExecConn(t, c, `PRAGMA defer_foreign_keys=ON`)
			// Prepared while defer_foreign_keys is on. Both rows go away in
			// this statement, so the deferred check passes.
			mustExecConn(t, c, `DELETE FROM t WHERE id >= ?`, 0)
			mustExecConn(t, c, `INSERT INTO t VALUES (1, NULL), (2, 1)`)
			// SQLite turns defer_foreign_keys off at commit. ON DELETE
			// RESTRICT must refuse the same DELETE the second time.
			_, err := c.ExecContext(context.Background(), `DELETE FROM t WHERE id >= ?`, 0)
			if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
				t.Fatalf("cache=%d: second DELETE error = %v, want FOREIGN KEY constraint failed", cache, err)
			}
		})

		t.Run(fmt.Sprintf("prepared_foreign_keys/cache=%d", cache), func(t *testing.T) {
			c := openStmtCacheConn(t, cache)
			mustExecConn(t, c, `PRAGMA foreign_keys=OFF; CREATE TABLE p(id INTEGER PRIMARY KEY); CREATE TABLE child(pid REFERENCES p(id))`)
			mustExecConn(t, c, `INSERT INTO child VALUES (?)`, 11)
			// Preparing the PRAGMA turns foreign_keys on for statements
			// prepared after it. Only stepping the PRAGMA expires statements
			// prepared before it, so close it unstepped.
			s, err := c.PrepareContext(context.Background(), `PRAGMA foreign_keys=ON`)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = c.ExecContext(context.Background(), `INSERT INTO child VALUES (?)`, 22)
			if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
				t.Fatalf("cache=%d: second INSERT error = %v, want FOREIGN KEY constraint failed", cache, err)
			}
		})
	}

	t.Run("writes", func(t *testing.T) {
		d := SQLiteDriver{}
		conn, err := d.Open(":memory:?_stmt_cache_size=8")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		c := conn.(*SQLiteConn)
		if !c.stmtCacheEnabled {
			t.Skip("statement cache disabled on this SQLite runtime")
		}
		// Set foreign_keys explicitly: the sqlite_foreign_keys build tag
		// turns it on by default.
		if _, err := c.Exec("PRAGMA foreign_keys=OFF; CREATE TABLE t (id INTEGER PRIMARY KEY)", nil); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		prepareAndClose := func(q string) driver.Stmt {
			t.Helper()
			stmt, err := c.prepareWithCache(ctx, q)
			if err != nil {
				t.Fatalf("prepareWithCache(%q): %v", q, err)
			}
			if err := stmt.Close(); err != nil {
				t.Fatalf("Close(%q): %v", q, err)
			}
			return stmt
		}
		const sel = "SELECT id FROM t"
		const ins = "INSERT INTO t (id) VALUES (?)"
		read, off := prepareAndClose(sel), prepareAndClose(ins)
		if prepareAndClose(ins) != off {
			t.Fatal("INSERT not reused with foreign keys off")
		}
		if _, err := c.Exec("PRAGMA foreign_keys=ON", nil); err != nil {
			t.Fatal(err)
		}
		if prepareAndClose(sel) != read {
			t.Fatal("SELECT not reused")
		}
		on := prepareAndClose(ins)
		if on == off || prepareAndClose(ins) != on {
			t.Fatal("expected a new INSERT reused with foreign keys on")
		}
		if _, err := c.Exec("BEGIN; PRAGMA defer_foreign_keys=ON", nil); err != nil {
			t.Fatal(err)
		}
		deferred := prepareAndClose(ins)
		if prepareAndClose(ins) != deferred {
			t.Fatal("INSERT not reused while checks are deferred")
		}
	})

	const pragma = "PRAGMA defer_foreign_keys=ON"
	const del = "DELETE FROM t WHERE id >= ?"
	for _, mode := range []string{"reprepare", "held pragma"} {
		t.Run(mode, func(t *testing.T) {
			c := openStmtCacheConn(t, 8)
			mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(id INTEGER PRIMARY KEY,p REFERENCES t(id) ON DELETE RESTRICT)")
			ctx := context.Background()
			// SQLite recompiles this statement on its second run, and the
			// driver sees no new PRAGMA.
			held, err := c.PrepareContext(ctx, pragma)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			deferChecks := func() {
				t.Helper()
				mustExecConn(t, c, "BEGIN")
				if _, err := held.Exec(); err != nil {
					t.Fatal(err)
				}
			}
			deferChecks()
			mustExecConn(t, c, "COMMIT")
			if mode == "reprepare" {
				mustExecConn(t, c, del, 0)
			}
			// Prepare a write under immediate checks before deferring again.
			mustExecConn(t, c, "INSERT INTO t VALUES (?,NULL),(2,1)", 1)
			deferChecks()
			mustExecConn(t, c, del, 0)
			mustExecConn(t, c, "COMMIT")
			mustExecConn(t, c, "INSERT INTO t VALUES (1,NULL),(2,1)")
			if _, err := c.ExecContext(ctx, del, 0); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
				t.Fatalf("DELETE after COMMIT: got %v, want foreign key failure", err)
			}
		})
	}
}

func TestStmtCacheWriteSettings(t *testing.T) {
	ctx := context.Background()
	for _, how := range []string{"explain", "invalid"} {
		t.Run(how, func(t *testing.T) {
			c := openStmtCacheConn(t, 8)
			mustExecConn(t, c, "PRAGMA foreign_keys=ON; PRAGMA ignore_check_constraints=ON; CREATE TABLE t(x CHECK(x<0))")
			const ins = "INSERT INTO t VALUES(?)"
			mustExecConn(t, c, ins, 1)
			const q = "PrAgMa ignore_check_constraints=OFF"
			if how == "explain" {
				mustExecConn(t, c, "EXPLAIN "+q)
			} else if _, err := c.PrepareContext(ctx, q+" garbage"); err == nil {
				t.Fatal("expected syntax error")
			}
			if _, err := c.ExecContext(ctx, ins, 1); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
				t.Fatalf("INSERT: got %v, want CHECK constraint failed", err)
			}
		})
	}

	t.Run("limit while rows are open", func(t *testing.T) {
		c := openStmtCacheConn(t, 8)
		mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
		const ins = "INSERT INTO t VALUES(?)"
		rows, err := c.QueryContext(ctx, ins, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		// Lower the limit while the write is in use, before it is cached.
		if err := c.Raw(func(raw any) error {
			raw.(*SQLiteConn).SetLimit(SQLITE_LIMIT_VARIABLE_NUMBER, 0)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ExecContext(ctx, ins, 2); err == nil || !strings.Contains(err.Error(), "too many SQL variables") {
			t.Fatalf("INSERT: got %v, want too many SQL variables", err)
		}
	})

	for _, kind := range []string{"scalar", "aggregate"} {
		t.Run(kind, func(t *testing.T) {
			c := openStmtCacheConn(t, 8)
			mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
			if err := c.Raw(func(raw any) error {
				return raw.(*SQLiteConn).RegisterFunc("f", func(...int64) int64 { return 1 }, true)
			}); err != nil {
				t.Fatal(err)
			}
			const insert = "INSERT INTO t SELECT f(?)"
			mustExecConn(t, c, insert, 2)
			if err := c.Raw(func(raw any) error {
				conn := raw.(*SQLiteConn)
				if kind == "aggregate" {
					return conn.RegisterAggregator("f", func() *sumAggregator { return new(sumAggregator) }, true)
				}
				return conn.RegisterFunc("f", func(x int64) int64 { return x }, true)
			}); err != nil {
				t.Fatal(err)
			}
			mustExecConn(t, c, insert, 2)
			var got int
			if err := c.QueryRowContext(ctx, "SELECT x FROM t WHERE rowid=2").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != 2 {
				t.Fatalf("second INSERT stored %d, want 2", got)
			}
		})
	}
}

func TestStmtCacheWriteAuthorizer(t *testing.T) {
	c := openStmtCacheConn(t, 8)
	mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
	const del = "DELETE FROM t WHERE x=?"
	deny := false
	if err := c.Raw(func(raw any) error {
		raw.(*SQLiteConn).RegisterAuthorizer(func(op int, _, _, _ string) int {
			if op == SQLITE_DELETE && deny {
				return SQLITE_DENY
			}
			return SQLITE_OK
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mustExecConn(t, c, del, 2)
	deny = true
	if _, err := c.ExecContext(context.Background(), del, 3); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Fatalf("DELETE: got %v, want authorization failure", err)
	}
}

func TestStmtCacheWriteAuthorizerRemovedDuringPrepare(t *testing.T) {
	c := openStmtCacheConn(t, 8)
	mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE src(x); INSERT INTO src VALUES(42); CREATE TABLE dst(x)")
	if err := c.Raw(func(raw any) error {
		conn := raw.(*SQLiteConn)
		conn.RegisterAuthorizer(func(op int, table, column, _ string) int {
			if op == SQLITE_READ && table == "src" && column == "x" {
				conn.RegisterAuthorizer(nil)
				return SQLITE_IGNORE
			}
			return SQLITE_OK
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const ins = "INSERT INTO dst SELECT x FROM src WHERE rowid=?"
	mustExecConn(t, c, ins, 1)
	mustExecConn(t, c, ins, 1)
	var first, second sql.NullInt64
	if err := c.QueryRowContext(context.Background(), "SELECT a.x, b.x FROM dst a, dst b WHERE a.rowid=1 AND b.rowid=2").Scan(&first, &second); err != nil {
		t.Fatal(err)
	}
	if first.Valid || !second.Valid || second.Int64 != 42 {
		t.Fatalf("INSERTs stored %v and %v, want NULL and 42", first, second)
	}
}

func openStmtCacheConn(t *testing.T, cache int) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite3", fmt.Sprintf(":memory:?_stmt_cache_size=%d", cache))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func mustExecConn(t *testing.T, c *sql.Conn, query string, args ...any) {
	t.Helper()
	if _, err := c.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func cacheKeys(c *SQLiteConn) map[string]int {
	out := make(map[string]int)
	for _, s := range c.stmtCache {
		out[s.cacheKey]++
	}
	return out
}

func cacheCount(c *SQLiteConn, q string) int {
	n := 0
	for _, s := range c.stmtCache {
		if s.cacheKey == q {
			n++
		}
	}
	return n
}

// TestStmtCacheCloseReportsResetError verifies that closing a cached write
// reports the error from the reset that ends it. Resetting an INSERT ...
// RETURNING whose rows were not all read commits it, and in rollback journal
// mode that commit gets SQLITE_BUSY while another connection reads. The
// error must not be lost when the statement is finalized instead of cached.
func TestStmtCacheCloseReportsResetError(t *testing.T) {
	if _, n, _ := Version(); n < 3035000 {
		t.Skip("RETURNING needs SQLite 3.35.0")
	}
	path := filepath.Join(t.TempDir(), "busy.db")
	d := SQLiteDriver{}
	open := func(dsn string) *SQLiteConn {
		t.Helper()
		conn, err := d.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn.(*SQLiteConn)
	}
	w := open("file:" + path + "?_journal_mode=DELETE&_busy_timeout=0&_foreign_keys=0&_stmt_cache_size=4")
	if !w.stmtCacheEnabled {
		t.Skip("statement cache disabled on this SQLite runtime")
	}
	if _, err := w.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY)", nil); err != nil {
		t.Fatal(err)
	}

	// Hold a read lock from another connection.
	r := open("file:" + path + "?_journal_mode=DELETE&_busy_timeout=0")
	if _, err := r.Exec("BEGIN; SELECT * FROM t", nil); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rows, err := r.query(ctx, "SELECT count(*) FROM t", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if err := rows.Next(make([]driver.Value, 1)); err != nil {
		t.Fatal(err)
	}

	const ins = "INSERT INTO t (id) VALUES (1), (2) RETURNING id"
	wrows, err := w.query(ctx, ins, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wrows.Next(make([]driver.Value, 1)); err != nil {
		t.Fatal(err)
	}
	err = wrows.Close()
	if err == nil {
		t.Fatal("Close succeeded although the commit could not get its lock")
	}
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Close error = %v, want SQLITE_BUSY", err)
	}
	if cacheCount(w, ins) != 0 {
		t.Fatalf("a statement whose reset failed should not be cached, got %#v", cacheKeys(w))
	}
}

func TestStmtCacheCloseCommitHookCallsConn(t *testing.T) {
	if _, n, _ := Version(); n < 3035000 {
		t.Skip("RETURNING needs SQLite 3.35.0")
	}
	d := SQLiteDriver{}
	conn, err := d.Open("file:commithook?mode=memory&_foreign_keys=0&_stmt_cache_size=4")
	if err != nil {
		t.Fatal(err)
	}
	c := conn.(*SQLiteConn)
	if !c.stmtCacheEnabled {
		conn.Close()
		t.Skip("statement cache disabled on this SQLite runtime")
	}
	if _, err := c.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY)", nil); err != nil {
		t.Fatal(err)
	}
	commits := 0
	c.RegisterCommitHook(func() int {
		// Closing rows below commits from inside the reset; the hook
		// must be able to use the connection.
		c.AutoCommit()
		commits++
		return 0
	})

	const ins = "INSERT INTO t (id) VALUES (1), (2) RETURNING id"
	done := make(chan error, 1)
	go func() {
		rows, err := c.query(context.Background(), ins, nil)
		if err != nil {
			done <- err
			return
		}
		if err := rows.Next(make([]driver.Value, 1)); err != nil {
			done <- err
			return
		}
		done <- rows.Close()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		// Leave conn open: closing it would block on the deadlock too.
		t.Fatal("Close deadlocked when the commit hook called AutoCommit")
	}
	defer conn.Close()
	if commits != 1 {
		t.Fatalf("commit hook ran %d times, want 1", commits)
	}
	if cacheCount(c, ins) != 1 {
		t.Fatalf("statement should be cached, got %#v", cacheKeys(c))
	}
}

func TestStmtCacheConcurrentAuthorizer(t *testing.T) {
	c := openStmtCacheConn(t, 8)
	mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
	const insert = "INSERT INTO t VALUES(?)"
	mustExecConn(t, c, insert, 1)
	if err := c.Raw(func(raw any) error {
		conn := raw.(*SQLiteConn)
		done := make(chan struct{})
		go func() {
			for i := 0; i < 100; i++ {
				conn.RegisterAuthorizer(func(int, string, string, string) int { return SQLITE_OK })
				conn.RegisterAuthorizer(nil)
			}
			close(done)
		}()
		defer func() { <-done }()
		for i := 0; i < 100; i++ {
			if _, err := conn.Exec(insert, []driver.Value{int64(i)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
