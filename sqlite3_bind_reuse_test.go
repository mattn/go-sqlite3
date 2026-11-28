// Copyright (C) 2019 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo

package sqlite3

import (
	"context"
	"database/sql/driver"
	"io"
	"testing"
)

// openCountingCompiles opens a connection whose authorizer counts its
// calls. SQLite calls the authorizer while it compiles a statement and
// never while it runs one, so the count moves only when a statement is
// prepared or re-prepared.
func openCountingCompiles(t testing.TB, dsn string) (*SQLiteConn, *int) {
	t.Helper()
	calls := new(int)
	d := SQLiteDriver{
		ConnectHook: func(c *SQLiteConn) error {
			c.RegisterAuthorizer(func(int, string, string, string) int {
				*calls++
				return SQLITE_OK
			})
			return nil
		},
	}
	conn, err := d.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := conn.(*SQLiteConn)
	_, err = c.exec(context.Background(), `
		CREATE TABLE t (a INTEGER, b TEXT);
		CREATE TABLE u (a INTEGER, b TEXT);
		INSERT INTO t VALUES (1, 'x'), (2, 'y'), (3, 'z');`, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, calls
}

func positional(vals ...driver.Value) []driver.NamedValue {
	args := make([]driver.NamedValue, len(vals))
	for i, v := range vals {
		args[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return args
}

// readRows returns every row of rows and closes it.
func readRows(t testing.TB, rows driver.Rows) [][]driver.Value {
	t.Helper()
	defer rows.Close()
	var out [][]driver.Value
	for {
		dest := make([]driver.Value, len(rows.Columns()))
		err := rows.Next(dest)
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, dest)
	}
}

func wantNoCompiles(t *testing.T, calls, runs int) {
	t.Helper()
	if calls != 0 {
		t.Fatalf(
			"authorizer ran %d times in %d repeat runs, want 0",
			calls, runs,
		)
	}
}

// sameRow reports whether got is the single two-column row want.
func sameRow(got [][]driver.Value, want []driver.Value) bool {
	return len(got) == 1 && got[0][0] == want[0] && got[0][1] == want[1]
}

// TestRebindKeepsCompiledStatement runs statements whose plan depends on
// a bound value again and again with the same arguments. SQLite keeps
// the compiled statement when a parameter is bound to the value it
// already has, so no run after the first may compile anything.
func TestRebindKeepsCompiledStatement(t *testing.T) {
	ctx := context.Background()
	const runs = 20

	t.Run("prepared query", func(t *testing.T) {
		c, calls := openCountingCompiles(t, ":memory:")
		stmt, err := c.Prepare("SELECT a FROM t ORDER BY a LIMIT ?")
		if err != nil {
			t.Fatal(err)
		}
		defer stmt.Close()
		for i := 0; i <= runs; i++ {
			if i == 1 {
				*calls = 0
			}
			args := positional(int64(2))
			rows, err := stmt.(*SQLiteStmt).query(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(readRows(t, rows)); got != 2 {
				t.Fatalf("run %d: got %d rows, want 2", i, got)
			}
		}
		wantNoCompiles(t, *calls, runs)
	})

	t.Run("prepared exec", func(t *testing.T) {
		c, calls := openCountingCompiles(t, ":memory:")
		stmt, err := c.Prepare(
			"INSERT INTO u SELECT a, b FROM t ORDER BY a LIMIT ?")
		if err != nil {
			t.Fatal(err)
		}
		defer stmt.Close()
		for i := 0; i <= runs; i++ {
			if i == 1 {
				*calls = 0
			}
			args := positional(int64(2))
			res, err := stmt.(*SQLiteStmt).exec(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n != 2 {
				t.Fatalf("run %d: inserted %d rows, want 2", i, n)
			}
		}
		wantNoCompiles(t, *calls, runs)
	})

	t.Run("statement cache", func(t *testing.T) {
		c, calls := openCountingCompiles(t, ":memory:?_stmt_cache_size=4")
		if !c.stmtCacheEnabled {
			t.Skip("statement cache disabled on this SQLite runtime")
		}
		for i := 0; i <= runs; i++ {
			if i == 1 {
				*calls = 0
			}
			rows, err := c.query(ctx,
				"SELECT a FROM t ORDER BY a LIMIT ?", positional(int64(2)))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(readRows(t, rows)); got != 2 {
				t.Fatalf("run %d: got %d rows, want 2", i, got)
			}
		}
		wantNoCompiles(t, *calls, runs)
	})
}

// TestUnboundParameterIsNullOnReuse checks that a parameter a run leaves
// unbound reads as NULL and not as the value an earlier run bound to it.
func TestUnboundParameterIsNullOnReuse(t *testing.T) {
	ctx := context.Background()
	named := func(name string, v driver.Value) driver.NamedValue {
		return driver.NamedValue{Name: name, Value: v}
	}
	cases := []struct {
		name   string
		query  string
		first  []driver.NamedValue
		second []driver.NamedValue
		want   []driver.Value
	}{
		{
			name:   "fewer positional arguments",
			query:  "SELECT ?, ?",
			first:  positional(int64(1), "one"),
			second: positional(int64(2)),
			want:   []driver.Value{int64(2), nil},
		},
		{
			name:   "no arguments",
			query:  "SELECT ?, ?",
			first:  positional(int64(1), "one"),
			second: nil,
			want:   []driver.Value{nil, nil},
		},
		{
			name:  "name that matches no parameter",
			query: "SELECT :a, :b",
			first: []driver.NamedValue{
				named("a", int64(1)), named("b", "one"),
			},
			second: []driver.NamedValue{
				named("a", int64(2)), named("x", "two"),
			},
			want: []driver.Value{int64(2), nil},
		},
		{
			name:   "gap in the ordinals",
			query:  "SELECT ?, ?",
			first:  positional(int64(1), "one"),
			second: []driver.NamedValue{{Ordinal: 2, Value: "two"}},
			want:   []driver.Value{nil, "two"},
		},
		{
			// As many arguments as parameters, so only the ordinal
			// check can tell that parameter 1 is left unbound.
			name:  "repeated ordinal",
			query: "SELECT ?, ?",
			first: positional(int64(1), "one"),
			second: []driver.NamedValue{
				{Ordinal: 2, Value: "dup"}, {Ordinal: 2, Value: "two"},
			},
			want: []driver.Value{nil, "two"},
		},
	}
	for _, tc := range cases {
		t.Run("query/"+tc.name, func(t *testing.T) {
			c, _ := openCountingCompiles(t, ":memory:")
			stmt, err := c.Prepare(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer stmt.Close()
			var got [][]driver.Value
			for _, args := range [][]driver.NamedValue{tc.first, tc.second} {
				rows, err := stmt.(*SQLiteStmt).query(ctx, args)
				if err != nil {
					t.Fatal(err)
				}
				got = readRows(t, rows)
			}
			if !sameRow(got, tc.want) {
				t.Fatalf("second run returned %v, want [%v]", got, tc.want)
			}
		})
		t.Run("exec/"+tc.name, func(t *testing.T) {
			c, _ := openCountingCompiles(t, ":memory:")
			insert := "INSERT INTO u " + tc.query
			stmt, err := c.Prepare(insert)
			if err != nil {
				t.Fatal(err)
			}
			defer stmt.Close()
			for _, args := range [][]driver.NamedValue{tc.first, tc.second} {
				if _, err := stmt.(*SQLiteStmt).exec(ctx, args); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := c.query(ctx,
				"SELECT a, b FROM u ORDER BY rowid DESC LIMIT 1", nil)
			if err != nil {
				t.Fatal(err)
			}
			got := readRows(t, rows)
			if !sameRow(got, tc.want) {
				t.Fatalf("second run stored %v, want [%v]", got, tc.want)
			}
		})
	}
}

// BenchmarkRebindLimit runs one prepared statement with LIMIT ? over and
// over with the same argument.
func BenchmarkRebindLimit(b *testing.B) {
	c, _ := openCountingCompiles(b, ":memory:")
	c.RegisterAuthorizer(nil)
	stmt, err := c.Prepare(
		"SELECT a, b FROM t WHERE a > ? ORDER BY a LIMIT ?")
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()
	ctx := context.Background()
	args := positional(int64(0), int64(2))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := stmt.(*SQLiteStmt).query(ctx, args)
		if err != nil {
			b.Fatal(err)
		}
		drainRows(b, rows)
	}
}
