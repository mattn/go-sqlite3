// This example uses SQLite's vec1 extension for vector search.
// vec1 is only built with the sqlite_vec1 tag:
//
//	go run -tags sqlite_vec1 .
//
// See https://sqlite.org/vec1 for the full reference.
package main

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"log"
	"math"

	_ "github.com/mattn/go-sqlite3"
)

// vecBlob encodes v in vec1's native format: 32-bit little-endian floats.
func vecBlob(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}

func main() {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	var info string
	if err := db.QueryRow(`SELECT vec1_info()`).Scan(&info); err != nil {
		log.Fatal("vec1 is not available; build with -tags sqlite_vec1: ", err)
	}
	fmt.Println("vec1:", info)

	// The first argument names the vector column; the rest are extra columns.
	if _, err := db.Exec(`CREATE VIRTUAL TABLE docs USING vec1(embedding, title)`); err != nil {
		log.Fatal(err)
	}
	// Use an exact (flat) index with cosine distance.
	if _, err := db.Exec(`INSERT INTO docs(cmd, arg) VALUES('rebuild', '{index:"flat", distance:"cos"}')`); err != nil {
		log.Fatal(err)
	}

	// Toy 4-dimensional "embeddings": fruit, vehicle, animal, color.
	docs := []struct {
		title string
		vec   []float32
	}{
		{"apple", []float32{0.9, 0.0, 0.1, 0.4}},
		{"banana", []float32{0.9, 0.0, 0.1, 0.3}},
		{"car", []float32{0.0, 0.9, 0.0, 0.2}},
		{"bicycle", []float32{0.1, 0.8, 0.0, 0.1}},
		{"cat", []float32{0.0, 0.0, 0.9, 0.1}},
		{"dog", []float32{0.1, 0.1, 0.9, 0.0}},
	}
	tx, err := db.Begin()
	if err != nil {
		log.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO docs(rowid, embedding, title) VALUES(?, ?, ?)`)
	if err != nil {
		log.Fatal(err)
	}
	for i, d := range docs {
		if _, err := stmt.Exec(i+1, vecBlob(d.vec), d.title); err != nil {
			log.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		log.Fatal(err)
	}

	// Find the 3 nearest neighbours of a query vector. The table-valued
	// arguments are the query vector and the search options.
	query := []float32{0.8, 0.1, 0.2, 0.3}
	rows, err := db.Query(`
		SELECT rowid, title, distance
		FROM docs(?, '{K:3}')
		ORDER BY distance`, vecBlob(query))
	if err != nil {
		log.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var title string
		var distance float64
		if err := rows.Scan(&id, &title, &distance); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%d %-8s %.4f\n", id, title, distance)
	}
	if err := rows.Err(); err != nil {
		log.Fatal(err)
	}
}
