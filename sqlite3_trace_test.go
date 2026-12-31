//go:build sqlite_trace || trace

package sqlite3

import (
	"database/sql"
	"testing"
)

func TestTraceProfileNoErrorForRows(t *testing.T) {
	var profiled []Error
	driverName := "sqlite3_" + t.Name()
	sql.Register(driverName, &SQLiteDriver{
		ConnectHook: func(conn *SQLiteConn) error {
			return conn.SetTrace(&TraceConfig{
				EventMask: TraceProfile,
				Callback: func(info TraceInfo) int {
					profiled = append(profiled, info.DBError)
					return 0
				},
			})
		},
	})
	db, err := sql.Open(driverName, ":memory:")
	if err != nil {
		t.Fatal("Failed to open database:", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	stmt, err := db.Prepare("SELECT 1 UNION ALL SELECT 2")
	if err != nil {
		t.Fatal("Failed to prepare statement:", err)
	}
	defer stmt.Close()

	// The first query is reset at its first row, the second runs to the end.
	var n int
	if err := stmt.QueryRow().Scan(&n); err != nil {
		t.Fatal("Failed to query row:", err)
	}
	rows, err := stmt.Query()
	if err != nil {
		t.Fatal("Failed to query rows:", err)
	}
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal("Failed to read rows:", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal("Failed to close rows:", err)
	}

	if len(profiled) != 2 {
		t.Fatalf("Expected 2 profile events, got %d", len(profiled))
	}
	for i, dbErr := range profiled {
		if dbErr.Code != 0 || dbErr.ExtendedCode != 0 {
			t.Errorf("Query %d succeeded but DBError is %d (%v)", i+1, dbErr.Code, dbErr)
		}
	}
}
