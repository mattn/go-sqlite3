//go:build cgo

package sqlite3

import (
	"path/filepath"
	"strings"
	"testing"
)

type countRows struct{ calls *int }

func (a *countRows) Step(string) { *a.calls++ }

func (a *countRows) Done() int { return *a.calls }

type registerFunctions func(c *SQLiteConn, function, aggregator any) error

func registerPlain(c *SQLiteConn, function, aggregator any) error {
	if err := c.RegisterFunc("app_effect", function, false); err != nil {
		return err
	}
	return c.RegisterAggregator("app_count", aggregator, false)
}

func openRegistered(t *testing.T, filename string, register registerFunctions, calls, steps *int) *SQLiteConn {
	conn, err := (&SQLiteDriver{ConnectHook: func(c *SQLiteConn) error {
		return register(c,
			func(s string) string { *calls++; return s },
			func() *countRows { return &countRows{steps} })
	}}).Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn.(*SQLiteConn)
}

func testCallsFromSchema(t *testing.T, register registerFunctions, refused bool) {
	var calls, steps int
	filename := filepath.Join(t.TempDir(), "schema.db")
	writer := openRegistered(t, filename, registerPlain, &calls, &steps)
	for _, query := range []string{
		"CREATE TABLE names(name TEXT)",
		"INSERT INTO names VALUES('a')",
		"CREATE TABLE inbox(name TEXT)",
		"CREATE TABLE log(name TEXT)",
		"CREATE VIEW effect_view AS SELECT app_effect(name) FROM names",
		"CREATE VIEW count_view AS SELECT app_count(name) FROM names",
		"CREATE TRIGGER inbox_insert AFTER INSERT ON inbox BEGIN INSERT INTO log VALUES(app_effect(NEW.name)); END",
	} {
		if _, err := writer.Exec(query, nil); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	reader := openRegistered(t, filename, register, &calls, &steps)
	if _, err := reader.Exec("PRAGMA trusted_schema=ON", nil); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		query      string
		count      *int
		fromSchema bool
	}{
		{"SELECT * FROM effect_view", &calls, true},
		{"INSERT INTO inbox VALUES('b')", &calls, true},
		{"SELECT * FROM count_view", &steps, true},
		{"SELECT app_effect('a')", &calls, false},
		{"SELECT app_count(name) FROM names", &steps, false},
	} {
		*tt.count = 0
		_, err := reader.Exec(tt.query, nil)
		if refused && tt.fromSchema {
			// SQLite 3.30 words the refusal "prohibited in triggers and views".
			if err == nil || *tt.count != 0 || !strings.Contains(err.Error(), "unsafe use of") && !strings.Contains(err.Error(), "prohibited in") {
				t.Errorf("%s: %d calls, error %v; want 0 calls and a refusal", tt.query, *tt.count, err)
			}
		} else if err != nil || *tt.count != 1 {
			t.Errorf("%s: %d calls, error %v; want 1 call and no error", tt.query, *tt.count, err)
		}
	}
}

func registerWithFlags(flags int) registerFunctions {
	return func(c *SQLiteConn, function, aggregator any) error {
		if err := c.RegisterFuncWithFlags("app_effect", function, flags); err != nil {
			return err
		}
		return c.RegisterAggregatorWithFlags("app_count", aggregator, flags)
	}
}

func TestRegisterWithDirectOnlyFlag(t *testing.T) {
	if _, version, _ := Version(); version < 3030000 {
		t.Skip("SQLITE_DIRECTONLY requires SQLite 3.30.0")
	}
	testCallsFromSchema(t, registerWithFlags(SQLITE_DIRECTONLY), true)
}

func TestRegisterWithoutDirectOnlyFlag(t *testing.T) {
	t.Run("RegisterFunc", func(t *testing.T) { testCallsFromSchema(t, registerPlain, false) })
}

func TestRegisterWithRefusedFlags(t *testing.T) {
	var count int
	c := openRegistered(t, ":memory:", func(*SQLiteConn, any, any) error { return nil }, &count, &count)
	refused := []int{0x40000000}
	if _, version, _ := Version(); version < 3030000 {
		refused = append(refused, SQLITE_DIRECTONLY)
	}
	for _, flags := range refused {
		if err := c.RegisterFuncWithFlags("f", func() int { return 0 }, flags); err == nil {
			t.Errorf("RegisterFuncWithFlags(%#x): no error", flags)
		}
		if err := c.RegisterAggregatorWithFlags("a", func() *countRows { return &countRows{&count} }, flags); err == nil {
			t.Errorf("RegisterAggregatorWithFlags(%#x): no error", flags)
		}
		for _, query := range []string{"SELECT f()", "SELECT a('x')"} {
			if _, err := c.Exec(query, nil); err == nil || !strings.Contains(err.Error(), "no such function") {
				t.Errorf("%s: error %v; want no such function", query, err)
			}
		}
	}
}
