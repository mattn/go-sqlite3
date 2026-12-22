//go:build sqlite_geopoly && cgo && !libsqlite3

package sqlite3

import (
	"database/sql"
	"testing"
)

func TestGeopoly(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec("CREATE VIRTUAL TABLE shapes USING geopoly(name)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO shapes(_shape, name) VALUES (?, ?)", "[[0,0],[3,0],[0,4],[0,0]]", "triangle"); err != nil {
		t.Fatal(err)
	}
	var area float64
	if err := db.QueryRow("SELECT geopoly_area(_shape) FROM shapes WHERE name = ?", "triangle").Scan(&area); err != nil {
		t.Fatal(err)
	}
	if area != 6 {
		t.Errorf("geopoly_area = %v, want 6", area)
	}
}
