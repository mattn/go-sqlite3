// Copyright (C) 2026 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package sqlite3_test

import (
	"database/sql"
	"testing"

	_ "github.com/rqlite/go-sqlite3"
)

// TestExecReturningRowsAffected checks that a statement with a RETURNING
// clause reports the rows it changed itself. Each statement changes a
// different number of rows to the one before it, so a count left behind by
// the earlier statement cannot pass.
func TestExecReturningRowsAffected(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		name     string
		query    string
		args     []any
		affected int64
		lastID   int64
	}{
		{
			name:     "insert",
			query:    `INSERT INTO t (v) VALUES ('a'), ('b'), ('c'), ('d'), ('e'), ('f')`,
			affected: 6,
			lastID:   6,
		},
		{
			name:     "insert returning",
			query:    `INSERT INTO t (v) VALUES ('g'), ('h') RETURNING id`,
			affected: 2,
			lastID:   8,
		},
		{
			name:     "insert returning args",
			query:    `INSERT INTO t (v) VALUES (?), (?), (?) RETURNING id`,
			args:     []any{"i", "j", "k"},
			affected: 3,
			lastID:   11,
		},
		{
			name:     "update returning",
			query:    `UPDATE t SET v = 'z' WHERE id = 1 RETURNING id`,
			affected: 1,
			lastID:   11,
		},
		{
			name:     "delete returning args",
			query:    `DELETE FROM t WHERE id > ? RETURNING id`,
			args:     []any{9},
			affected: 2,
			lastID:   11,
		},
	}
	for _, step := range steps {
		res, err := db.Exec(step.query, step.args...)
		if err != nil {
			t.Fatalf("%s: Exec(%q) error: %v", step.name, step.query, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			t.Fatal(err)
		}
		if affected != step.affected {
			t.Fatalf("%s: RowsAffected=%d, want %d", step.name, affected, step.affected)
		}
		lastID, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if lastID != step.lastID {
			t.Fatalf("%s: LastInsertId=%d, want %d", step.name, lastID, step.lastID)
		}
	}
}

// TestExecReturningCommitError checks that an error raised as a statement
// with a RETURNING clause commits is returned. The foreign key is deferred,
// so it is only checked at commit, after the statement has returned its row.
func TestExecReturningCommitError(t *testing.T) {
	cases := []struct {
		name  string
		query string
		args  []any
	}{
		{name: "no args", query: `INSERT INTO child (parent_id) VALUES (99) RETURNING id`},
		{name: "args", query: `INSERT INTO child (parent_id) VALUES (?) RETURNING id`, args: []any{99}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite3", ":memory:?_foreign_keys=1")
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(1)
			defer db.Close()

			for _, query := range []string{
				`CREATE TABLE parent (id INTEGER PRIMARY KEY)`,
				`CREATE TABLE child (
					id INTEGER PRIMARY KEY,
					parent_id INTEGER REFERENCES parent (id) DEFERRABLE INITIALLY DEFERRED)`,
			} {
				if _, err := db.Exec(query); err != nil {
					t.Fatalf("Exec(%q) error: %v", query, err)
				}
			}

			if _, err := db.Exec(tc.query, tc.args...); err == nil {
				t.Fatalf("Exec(%q) returned no error for a row with no parent", tc.query)
			}

			var n int
			if err := db.QueryRow(`SELECT count(*) FROM child`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatalf("child has %d rows, want 0", n)
			}
		})
	}
}
