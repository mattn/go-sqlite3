// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo

package sqlite3

import (
	"database/sql"
	"net/url"
	"reflect"
	"testing"
	"time"
)

func TestTimestampWithTimeZone(t *testing.T) {
	const input = "2024-02-03T06:35:06.123456789+02:30"
	for _, zone := range []string{"UTC", "Asia/Tokyo"} {
		for _, decl := range []string{"TIMESTAMP WITH TIME ZONE", `"TiMeStAmP  WiTh TiMe ZoNe"`, "TIMESTAMP", "TEXT", `" DATE "`} {
			t.Run(zone+"/"+decl, func(t *testing.T) {
				db, err := sql.Open("sqlite3", ":memory:?_loc="+url.QueryEscape(zone))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				db.SetMaxOpenConns(1)
				if _, err := db.Exec("CREATE TABLE times (v " + decl + ")"); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec("INSERT INTO times VALUES (?)", input); err != nil {
					t.Fatal(err)
				}
				rows, err := db.Query("SELECT v FROM times")
				if err != nil {
					t.Fatal(err)
				}
				columns, err := rows.ColumnTypes()
				if err != nil {
					rows.Close()
					t.Fatal(err)
				}
				wantTime := decl != "TEXT" && decl != `" DATE "`
				wantScanType := reflect.TypeOf(sql.NullTime{})
				if decl == "TEXT" {
					wantScanType = reflect.TypeOf(sql.NullString{})
				} else if decl == `" DATE "` {
					wantScanType = reflect.TypeOf(new(any))
				}
				if columns[0].ScanType() != wantScanType {
					rows.Close()
					t.Fatalf("ScanType for %q: %v", decl, columns[0].ScanType())
				}
				if err := rows.Close(); err != nil {
					t.Fatal(err)
				}
				if !wantTime {
					var got string
					if err := db.QueryRow("SELECT v FROM times").Scan(&got); err != nil || got != input {
						t.Fatalf("TEXT got %q, err=%v", got, err)
					}
					return
				}
				loc, err := time.LoadLocation(zone)
				if err != nil {
					t.Fatal(err)
				}
				want := time.Date(2024, time.February, 3, 4, 5, 6, 123456789, time.UTC).In(loc)
				var got time.Time
				if err := db.QueryRow("SELECT v FROM times").Scan(&got); err != nil || !got.Equal(want) || got.Location().String() != zone {
					t.Fatalf("got %v, err=%v, want %v in %s", got, err, want, zone)
				}
			})
		}
	}
}

// TestTimestampSubMinuteOffset binds times whose zone offset is not a whole
// number of minutes, which is the case for old dates, and for the zero time, in
// most named time zones.
func TestTimestampSubMinuteOffset(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE times (v TIMESTAMP)"); err != nil {
		t.Fatal(err)
	}

	// Offsets of America/New_York and Europe/Amsterdam in the 19th century.
	west := time.FixedZone("LMT", -(4*3600 + 56*60 + 2))
	east := time.FixedZone("AMT", 19*60+32)
	for _, tt := range []struct {
		in   time.Time
		want string
	}{
		{time.Time{}.In(west), "0000-12-31 19:04:00-04:56"},
		{time.Time{}.In(east), "0001-01-01 00:20:00+00:20"},
		{time.Date(1880, time.May, 6, 7, 8, 9, 123456789, west), "1880-05-06 07:08:11.123456789-04:56"},
		{time.Date(1880, time.May, 6, 7, 8, 9, 123456789, east), "1880-05-06 07:08:37.123456789+00:20"},
		// Midnight must stay on the same day.
		{time.Date(1880, time.May, 6, 0, 0, 0, 0, west), "1880-05-06 00:00:02-04:56"},
		{time.Date(1880, time.May, 6, 0, 0, 0, 0, east), "1880-05-06 00:00:28+00:20"},
	} {
		if _, err := db.Exec("DELETE FROM times"); err != nil {
			t.Fatal(err)
		}
		// Exec and Query bind their arguments in different ways.
		if _, err := db.Exec("INSERT INTO times VALUES (?)", tt.in); err != nil {
			t.Fatal(err)
		}
		var got time.Time
		var text, queryText string
		if err := db.QueryRow("SELECT v, CAST(v AS TEXT), CAST(? AS TEXT) FROM times", tt.in).Scan(&got, &text, &queryText); err != nil {
			t.Fatal(err)
		}
		if !got.Equal(tt.in) || got.IsZero() != tt.in.IsZero() {
			t.Errorf("%v: got back %v", tt.in, got)
		}
		if text != tt.want || queryText != tt.want {
			t.Errorf("%v: Exec stored %q, Query bound %q, want %q", tt.in, text, queryText, tt.want)
		}
	}
}

// TestTimestampSubMinuteOffsetWithoutZone checks that a storage format without
// a zone offset keeps the wall clock time as it is.
func TestTimestampSubMinuteOffsetWithoutZone(t *testing.T) {
	defaultFormat := SQLiteTimestampFormats[0]
	SQLiteTimestampFormats[0] = "2006-01-02 15:04:05"
	defer func() { SQLiteTimestampFormats[0] = defaultFormat }()

	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	in := time.Date(1880, time.May, 6, 7, 8, 9, 0, time.FixedZone("LMT", -(4*3600+56*60+2)))
	const want = "1880-05-06 07:08:09"
	var got string
	if err := db.QueryRow("SELECT CAST(? AS TEXT)", in).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
