// Copyright (C) 2026 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build sqlite_vec1 && cgo

package sqlite3

import (
	"database/sql"
	"testing"
)

func TestVec1(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal("Failed to open database:", err)
	}
	defer db.Close()

	var info string
	if err := db.QueryRow(`SELECT vec1_info()`).Scan(&info); err != nil {
		t.Fatal("vec1_info:", err)
	}
	t.Log(info)

	stmts := []string{
		`CREATE VIRTUAL TABLE v USING vec1`,
		`INSERT INTO v(cmd, vector) VALUES('rebuild', '{index:"flat", distance:"l2"}')`,
		`INSERT INTO v(rowid, vector) VALUES(1, vec1_from_json('[0,0,0,0]'))`,
		`INSERT INTO v(rowid, vector) VALUES(2, vec1_from_json('[1,1,1,1]'))`,
		`INSERT INTO v(rowid, vector) VALUES(3, vec1_from_json('[5,5,5,5]'))`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}

	rows, err := db.Query(`SELECT rowid FROM v(vec1_from_json('[0.9,1,1.1,1]'), '{K:2}')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 2 || got[1] != 1 {
		t.Fatalf("got %v, want [2 1]", got)
	}
}
