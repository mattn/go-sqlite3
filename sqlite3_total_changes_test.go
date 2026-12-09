// Copyright (C) 2026 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package sqlite3_test

import (
	"context"
	"database/sql"
	"testing"

	sqlite3 "github.com/rqlite/go-sqlite3"
)

func TestTotalChanges(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	totalChanges := func() int64 {
		t.Helper()
		var n int64
		if err := conn.Raw(func(driverConn any) error {
			n = driverConn.(*sqlite3.SQLiteConn).TotalChanges()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if got := totalChanges(); got != 0 {
		t.Fatalf("TotalChanges=%d on a new connection, want 0", got)
	}

	// Each statement is followed by the total expected once it has run.
	steps := []struct {
		query string
		want  int64
	}{
		{`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`, 0},
		{`INSERT INTO t (v) VALUES ('a'), ('b'), ('c')`, 3},
		{`CREATE TABLE u (id INTEGER PRIMARY KEY)`, 3},
		{`UPDATE t SET v = 'z' WHERE id <= 2`, 5},
		{`UPDATE t SET v = 'z' WHERE id > 100`, 5},
		{`CREATE INDEX t_v ON t (v)`, 5},
		{`DROP TABLE u`, 5},
		{`DELETE FROM t WHERE id = 1`, 6},
		{`SELECT * FROM t`, 6},
		{`PRAGMA user_version = 5`, 6},
	}
	for _, step := range steps {
		if _, err := conn.ExecContext(ctx, step.query); err != nil {
			t.Fatalf("Exec(%q) error: %v", step.query, err)
		}
		if got := totalChanges(); got != step.want {
			t.Fatalf("TotalChanges=%d after %q, want %d", got, step.query, step.want)
		}
	}
}

func TestTotalChangesCountsTriggers(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	for _, query := range []string{
		`CREATE TABLE t (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE log (id INTEGER)`,
		`CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO log VALUES (new.id); END`,
	} {
		if _, err := conn.ExecContext(ctx, query); err != nil {
			t.Fatalf("Exec(%q) error: %v", query, err)
		}
	}

	// One row inserted directly, and one by the trigger.
	res, err := conn.ExecContext(ctx, `INSERT INTO t (id) VALUES (1)`)
	if err != nil {
		t.Fatal(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		t.Fatal(err)
	}
	if affected != 1 {
		t.Fatalf("RowsAffected=%d, want 1", affected)
	}

	var total int64
	if err := conn.Raw(func(driverConn any) error {
		total = driverConn.(*sqlite3.SQLiteConn).TotalChanges()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("TotalChanges=%d, want 2", total)
	}
}

func TestTotalChangesClosedConn(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO t (id) VALUES (1)`); err != nil {
		t.Fatal(err)
	}

	var sqliteConn *sqlite3.SQLiteConn
	if err := conn.Raw(func(driverConn any) error {
		sqliteConn = driverConn.(*sqlite3.SQLiteConn)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := sqliteConn.TotalChanges(); got != 1 {
		t.Fatalf("TotalChanges=%d before close, want 1", got)
	}

	// Closing the database closes the connection held in its pool.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if got := sqliteConn.TotalChanges(); got != 0 {
		t.Fatalf("TotalChanges=%d after close, want 0", got)
	}
}
