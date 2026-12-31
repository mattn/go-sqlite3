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
	"io/ioutil"
	"os"
	"path"
	"strings"
	"syscall"
	"testing"
)

func TestSimpleError(t *testing.T) {
	e := ErrError.Error()
	if e != "SQL logic error or missing database" && e != "SQL logic error" {
		t.Error("wrong error code: " + e)
	}
}

func TestErrorSQLOffset(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, version, _ := Version()
	const (
		singleSQL        = "SELEC 1"
		batchSQL         = "SELECT 'é';\n  SELEC 2\n\t "
		parameterizedSQL = "SELECT ?;\n  SELEC 2\n\t "
	)
	for _, tc := range []struct {
		name string
		want int
		run  func() error
	}{
		{"prepare at byte zero", 0, func() error {
			_, err := db.Prepare(singleSQL)
			return err
		}},
		{"exec without arguments", strings.Index(batchSQL, "SELEC 2"), func() error {
			_, err := db.Exec(batchSQL)
			return err
		}},
		{"exec with arguments", strings.Index(parameterizedSQL, "SELEC 2"), func() error {
			_, err := db.Exec(parameterizedSQL, 1)
			return err
		}},
		{"query with arguments", strings.Index(parameterizedSQL, "SELEC 2"), func() error {
			rows, err := db.QueryContext(context.Background(), parameterizedSQL, 1)
			if err == nil {
				rows.Close()
			}
			return err
		}},
		{"incomplete input has no token", -1, func() error {
			_, err := db.Exec("SELECT")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sqliteErr Error
			err := tc.run()
			if !errors.As(err, &sqliteErr) {
				t.Fatalf("expected SQLite error, got %v", err)
			}
			if sqliteErr.Code != ErrError {
				t.Fatalf("expected a SQL error, got %v", sqliteErr)
			}
			want := tc.want
			if version < 3038000 {
				want = -1
			}
			if got := sqliteErr.SQLOffset(); got != want {
				t.Errorf("SQLOffset() = %d, want %d (%v)", got, want, err)
			}
		})
	}

	if _, err := db.Exec("CREATE TABLE foo (x UNIQUE); INSERT INTO foo VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO foo VALUES (1)")
	var sqliteErr Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code != ErrConstraint || sqliteErr.SQLOffset() != -1 {
		t.Fatalf("expected a constraint error without a SQL offset, got %v (offset %d)", err, sqliteErr.SQLOffset())
	}
	if got := (Error{}).SQLOffset(); got != -1 {
		t.Errorf("zero Error offset = %d, want -1", got)
	}
}

// TestErrorNotRecordedOnConn covers SQLite calls that return an error code
// without recording it on the connection. The returned code must be reported,
// whatever an earlier statement left on the connection.
func TestErrorNotRecordedOnConn(t *testing.T) {
	conn, err := (&SQLiteDriver{}).Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := conn.(*SQLiteConn)
	if _, err := c.Exec("CREATE TABLE foo (id INTEGER PRIMARY KEY); INSERT INTO foo VALUES (1)", nil); err != nil {
		t.Fatal(err)
	}

	const unknownOp = 9999
	longName := strings.Repeat("f", 256) // SQLite accepts at most 255 bytes.
	for _, earlier := range []struct {
		name  string
		query string
		fails bool
	}{
		{"no earlier error", "SELECT 1", false},
		{"earlier constraint error", "INSERT INTO foo VALUES (1)", true},
		{"earlier SQL error", "SELECT * FROM missing", true},
	} {
		for _, tc := range []struct {
			name string
			want ErrNo
			call func() error
		}{
			{"SetFileControlInt unknown database", ErrError, func() error {
				return c.SetFileControlInt("missing", SQLITE_FCNTL_CHUNK_SIZE, 4096)
			}},
			{"SetFileControlInt unknown opcode", ErrNotFound, func() error {
				return c.SetFileControlInt("", unknownOp, 0)
			}},
			{"SetFileControlInt64 unknown database", ErrError, func() error {
				return c.SetFileControlInt64("missing", SQLITE_FCNTL_SIZE_LIMIT, 4096)
			}},
			{"SetFileControlInt64 unknown opcode", ErrNotFound, func() error {
				return c.SetFileControlInt64("", unknownOp, 0)
			}},
			{"RegisterFunc name too long", ErrMisuse, func() error {
				return c.RegisterFunc(longName, func() int64 { return 1 }, true)
			}},
			{"RegisterAggregator name too long", ErrMisuse, func() error {
				return c.RegisterAggregator(longName, func() *sumAggregator { return new(sumAggregator) }, true)
			}},
		} {
			t.Run(earlier.name+"/"+tc.name, func(t *testing.T) {
				if _, err := c.Exec(earlier.query, nil); (err != nil) != earlier.fails {
					t.Fatalf("%s: unexpected result: %v", earlier.query, err)
				}
				err := tc.call()
				if !errors.Is(err, tc.want) || err.Error() != tc.want.Error() {
					t.Errorf("got error %v, want %v", err, tc.want)
				}
			})
		}
	}
}

// TestErrorAfterConnClose uses statements that outlive their connection. The
// connection can no longer describe an error then, but the code returned by
// SQLite is still known.
func TestErrorAfterConnClose(t *testing.T) {
	conn, err := (&SQLiteDriver{}).Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := conn.(*SQLiteConn)
	if _, err := c.Exec("CREATE TABLE foo (id INTEGER PRIMARY KEY); INSERT INTO foo VALUES (1)", nil); err != nil {
		t.Fatal(err)
	}
	stmt, err := c.Prepare("INSERT INTO foo VALUES (?)")
	if err != nil {
		t.Fatal(err)
	}
	// The second row fails with an integer overflow.
	rows, err := c.Query("SELECT 1 UNION ALL SELECT abs(-9223372036854775808)", nil)
	if err != nil {
		t.Fatal(err)
	}
	dest := make([]driver.Value, 1)
	if err := rows.Next(dest); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := stmt.Exec([]driver.Value{int64(1)}); !errors.Is(err, ErrConstraint) {
		t.Errorf("Exec: got error %v, want %v", err, ErrConstraint)
	}
	if err := rows.Next(dest); !errors.Is(err, ErrError) {
		t.Errorf("Next: got error %v, want %v", err, ErrError)
	}
	if _, err := c.Prepare("SELECT 1"); !errors.Is(err, ErrMisuse) {
		t.Errorf("Prepare: got error %v, want %v", err, ErrMisuse)
	}
}

func TestCorruptDbErrors(t *testing.T) {
	dirName, err := ioutil.TempDir("", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dirName)

	dbFileName := path.Join(dirName, "test.db")
	f, err := os.Create(dbFileName)
	if err != nil {
		t.Error(err)
	}
	f.Write([]byte{1, 2, 3, 4, 5})
	f.Close()

	db, err := sql.Open("sqlite3", dbFileName)
	if err == nil {
		_, err = db.Exec("drop table foo")
	}

	sqliteErr, ok := err.(Error)
	if !ok {
		t.Fatal(err)
	}
	if sqliteErr.Code != ErrNotADB {
		t.Error("wrong error code for corrupted DB")
	}
	if err.Error() == "" {
		t.Error("wrong error string for corrupted DB")
	}
	db.Close()
}

func TestSqlLogicErrors(t *testing.T) {
	dirName, err := ioutil.TempDir("", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dirName)

	dbFileName := path.Join(dirName, "test.db")
	db, err := sql.Open("sqlite3", dbFileName)
	if err != nil {
		t.Error(err)
	}
	defer db.Close()

	_, err = db.Exec("CREATE TABLE Foo (id INTEGER PRIMARY KEY)")
	if err != nil {
		t.Error(err)
	}

	const expectedErr = "table Foo already exists"
	_, err = db.Exec("CREATE TABLE Foo (id INTEGER PRIMARY KEY)")
	if err.Error() != expectedErr {
		t.Errorf("Unexpected error: %s, expected %s", err.Error(), expectedErr)
	}

}

func TestExtendedErrorCodes_ForeignKey(t *testing.T) {
	dirName, err := ioutil.TempDir("", "sqlite3-err")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dirName)

	dbFileName := path.Join(dirName, "test.db")
	db, err := sql.Open("sqlite3", dbFileName)
	if err != nil {
		t.Error(err)
	}
	defer db.Close()

	_, err = db.Exec("PRAGMA foreign_keys=ON;")
	if err != nil {
		t.Errorf("PRAGMA foreign_keys=ON: %v", err)
	}

	_, err = db.Exec(`CREATE TABLE Foo (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value INTEGER NOT NULL,
		ref INTEGER NULL REFERENCES Foo (id),
		UNIQUE(value)
	);`)
	if err != nil {
		t.Error(err)
	}

	_, err = db.Exec("INSERT INTO Foo (ref, value) VALUES (100, 100);")
	if err == nil {
		t.Error("No error!")
	} else {
		sqliteErr := err.(Error)
		if sqliteErr.Code != ErrConstraint {
			t.Errorf("Wrong basic error code: %d != %d",
				sqliteErr.Code, ErrConstraint)
		}
		if sqliteErr.ExtendedCode != ErrConstraintForeignKey {
			t.Errorf("Wrong extended error code: %d != %d",
				sqliteErr.ExtendedCode, ErrConstraintForeignKey)
		}
	}

}

func TestExtendedErrorCodes_NotNull(t *testing.T) {
	dirName, err := ioutil.TempDir("", "sqlite3-err")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dirName)

	dbFileName := path.Join(dirName, "test.db")
	db, err := sql.Open("sqlite3", dbFileName)
	if err != nil {
		t.Error(err)
	}
	defer db.Close()

	_, err = db.Exec("PRAGMA foreign_keys=ON;")
	if err != nil {
		t.Errorf("PRAGMA foreign_keys=ON: %v", err)
	}

	_, err = db.Exec(`CREATE TABLE Foo (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value INTEGER NOT NULL,
		ref INTEGER NULL REFERENCES Foo (id),
		UNIQUE(value)
	);`)
	if err != nil {
		t.Error(err)
	}

	res, err := db.Exec("INSERT INTO Foo (value) VALUES (100);")
	if err != nil {
		t.Fatalf("Creating first row: %v", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("Retrieving last insert id: %v", err)
	}

	_, err = db.Exec("INSERT INTO Foo (ref) VALUES (?);", id)
	if err == nil {
		t.Error("No error!")
	} else {
		sqliteErr := err.(Error)
		if sqliteErr.Code != ErrConstraint {
			t.Errorf("Wrong basic error code: %d != %d",
				sqliteErr.Code, ErrConstraint)
		}
		if sqliteErr.ExtendedCode != ErrConstraintNotNull {
			t.Errorf("Wrong extended error code: %d != %d",
				sqliteErr.ExtendedCode, ErrConstraintNotNull)
		}
	}

}

func TestExtendedErrorCodes_Unique(t *testing.T) {
	dirName, err := ioutil.TempDir("", "sqlite3-err")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dirName)

	dbFileName := path.Join(dirName, "test.db")
	db, err := sql.Open("sqlite3", dbFileName)
	if err != nil {
		t.Error(err)
	}
	defer db.Close()

	_, err = db.Exec("PRAGMA foreign_keys=ON;")
	if err != nil {
		t.Errorf("PRAGMA foreign_keys=ON: %v", err)
	}

	_, err = db.Exec(`CREATE TABLE Foo (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		value INTEGER NOT NULL,
		ref INTEGER NULL REFERENCES Foo (id),
		UNIQUE(value)
	);`)
	if err != nil {
		t.Error(err)
	}

	res, err := db.Exec("INSERT INTO Foo (value) VALUES (100);")
	if err != nil {
		t.Fatalf("Creating first row: %v", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("Retrieving last insert id: %v", err)
	}

	_, err = db.Exec("INSERT INTO Foo (ref, value) VALUES (?, 100);", id)
	if err == nil {
		t.Error("No error!")
	} else {
		sqliteErr := err.(Error)
		if sqliteErr.Code != ErrConstraint {
			t.Errorf("Wrong basic error code: %d != %d",
				sqliteErr.Code, ErrConstraint)
		}
		if sqliteErr.ExtendedCode != ErrConstraintUnique {
			t.Errorf("Wrong extended error code: %d != %d",
				sqliteErr.ExtendedCode, ErrConstraintUnique)
		}
		extended := sqliteErr.Code.Extend(3).Error()
		expected := "constraint failed"
		if extended != expected {
			t.Errorf("Wrong basic error code: %q != %q",
				extended, expected)
		}
	}
}

func TestError_SystemErrno(t *testing.T) {
	_, n, _ := Version()
	if n < 3012000 {
		t.Skip("sqlite3_system_errno requires sqlite3 >= 3.12.0")
	}

	// open a non-existent database in read-only mode so we get an IO error.
	db, err := sql.Open("sqlite3", "file:nonexistent.db?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	err = db.Ping()
	if err == nil {
		t.Fatal("expected error pinging read-only non-existent database, but got nil")
	}

	serr, ok := err.(Error)
	if !ok {
		t.Fatalf("expected error to be of type Error, but got %[1]T %[1]v", err)
	}

	if serr.SystemErrno == 0 {
		t.Fatal("expected SystemErrno to be set")
	}

	if !os.IsNotExist(serr.SystemErrno) {
		t.Errorf("expected SystemErrno to be a not exists error, but got %v", serr.SystemErrno)
	}

	if !errors.Is(err, serr.SystemErrno) {
		t.Errorf("errors.Is(err, SystemErrno) = false, want true")
	}
	if !errors.Is(err, ErrCantOpen) && !errors.Is(err, ErrIoErr) {
		t.Errorf("errors.Is(err, ErrCantOpen|ErrIoErr) = false for %v (code=%v)", err, serr.Code)
	}
}

func TestError_Is(t *testing.T) {
	err := Error{
		Code:         ErrConstraint,
		ExtendedCode: ErrConstraintUnique,
	}

	if !errors.Is(err, ErrConstraint) {
		t.Error("errors.Is(err, ErrConstraint) = false, want true")
	}
	if !errors.Is(err, ErrConstraintUnique) {
		t.Error("errors.Is(err, ErrConstraintUnique) = false, want true")
	}
	if errors.Is(err, ErrBusy) {
		t.Error("errors.Is(err, ErrBusy) = true, want false")
	}
	if errors.Is(err, ErrConstraintForeignKey) {
		t.Error("errors.Is(err, ErrConstraintForeignKey) = true, want false")
	}
	if errors.Is(err, syscall.ENOENT) {
		t.Error("errors.Is(err, ENOENT) = true, want false when SystemErrno is unset")
	}

	err.SystemErrno = syscall.ENOENT
	if !errors.Is(err, syscall.ENOENT) {
		t.Error("errors.Is(err, ENOENT) = false, want true")
	}
	if errors.Is(err, syscall.EACCES) {
		t.Error("errors.Is(err, EACCES) = true, want false")
	}
}

func TestError_As(t *testing.T) {
	err := Error{
		Code:         ErrConstraint,
		ExtendedCode: ErrConstraintUnique,
		SystemErrno:  syscall.ENOENT,
	}

	var code ErrNo
	if !errors.As(err, &code) {
		t.Fatal("errors.As(err, *ErrNo) = false, want true")
	}
	if code != ErrConstraint {
		t.Errorf("ErrNo = %v, want %v", code, ErrConstraint)
	}

	var extended ErrNoExtended
	if !errors.As(err, &extended) {
		t.Fatal("errors.As(err, *ErrNoExtended) = false, want true")
	}
	if extended != ErrConstraintUnique {
		t.Errorf("ErrNoExtended = %v, want %v", extended, ErrConstraintUnique)
	}

	var errno syscall.Errno
	if !errors.As(err, &errno) {
		t.Fatal("errors.As(err, *syscall.Errno) = false, want true")
	}
	if errno != syscall.ENOENT {
		t.Errorf("syscall.Errno = %v, want %v", errno, syscall.ENOENT)
	}

	errNoSys := Error{Code: ErrBusy}
	if errors.As(errNoSys, &errno) {
		t.Error("errors.As(err, *syscall.Errno) = true, want false when SystemErrno is unset")
	}
}

func TestError_Is_FromDB(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`CREATE TABLE Foo (
		id INTEGER PRIMARY KEY,
		value INTEGER NOT NULL UNIQUE
	)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO Foo (value) VALUES (1)"); err != nil {
		t.Fatal(err)
	}

	_, err = db.Exec("INSERT INTO Foo (value) VALUES (1)")
	if err == nil {
		t.Fatal("expected unique constraint error")
	}
	if !errors.Is(err, ErrConstraint) {
		t.Errorf("errors.Is(err, ErrConstraint) = false, want true; err=%v", err)
	}
	if !errors.Is(err, ErrConstraintUnique) {
		t.Errorf("errors.Is(err, ErrConstraintUnique) = false, want true; err=%v", err)
	}
}
