// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo
// +build cgo

package sqlite3

import (
	"bytes"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"testing"
)

// ChaCha20 keystream blocks from RFC 8439, Appendix A.1. All use an all-zero
// nonce, which is what the seeded functions use.
const (
	// Test Vector #1: all-zero key, block counter 0.
	chachaZeroKeyBlock0 = "76b8e0ada0f13d90405d6ae55386bd28bdd219b8a08ded1aa836efcc8b770dc7" +
		"da41597c5157488d7724e03fb8d84a376a43b8f41518a11cc387b669b2ee6586"
	// Test Vector #2: all-zero key, block counter 1.
	chachaZeroKeyBlock1 = "9f07e7be5551387a98ba977c732d080dcb0f29a048e3656912c6533e32ee7aed" +
		"29b721769ce64e43d57133b074d839d531ed1f28510afb45ace10a1f4b794d6f"
	// Test Vector #3: key of 31 zero bytes then 0x01, block counter 1.
	chachaOneKeyBlock1 = "3aeb5224ecf849929b9d828db1ced4dd832025e8018b8160b82284f3c949aa5a" +
		"8eca00bbb4a73bdad192b5c42f73f2fd4e273644c8b36125a64addeb006c13a0"
)

// Test_SeededRandom_RFC8439 tests that the bytes returned by randomblob()
// are the ChaCha20 keystream for the seed.
func Test_SeededRandom_RFC8439(t *testing.T) {
	c := openSeededRandomConn(t)

	var zeroKey [RandomSeedSize]byte
	mustSeedRandom(t, c, zeroKey)
	exp := append(mustDecodeHex(t, chachaZeroKeyBlock0), mustDecodeHex(t, chachaZeroKeyBlock1)...)
	if got := queryBlob(t, c, `SELECT randomblob(128)`); !bytes.Equal(got, exp) {
		t.Fatalf("zero key: exp %x, got %x", exp, got)
	}

	var oneKey [RandomSeedSize]byte
	oneKey[RandomSeedSize-1] = 1
	mustSeedRandom(t, c, oneKey)
	exp = mustDecodeHex(t, chachaOneKeyBlock1)
	if got := queryBlob(t, c, `SELECT randomblob(128)`)[64:]; !bytes.Equal(got, exp) {
		t.Fatalf("one key, second block: exp %x, got %x", exp, got)
	}
}

// Test_SeededRandom_Random tests that random() returns 8 bytes of the
// keystream as a little-endian integer, with a negative value mapped as the
// built-in function maps it.
func Test_SeededRandom_Random(t *testing.T) {
	c := openSeededRandomConn(t)
	stream := mustDecodeHex(t, chachaZeroKeyBlock0)

	// Of the first two values in this stream one is negative before it is
	// mapped and one is not, so both cases are tested.
	if a, b := int64(binary.LittleEndian.Uint64(stream[0:8])), int64(binary.LittleEndian.Uint64(stream[8:16])); (a < 0) == (b < 0) {
		t.Fatalf("test vector does not cover both signs: %d, %d", a, b)
	}

	mustSeedRandom(t, c, [RandomSeedSize]byte{})
	row := queryRow(t, c, `SELECT random(), random(), random()`)
	for i, v := range row {
		if got, exp := v.(int64), seededRandomInt(stream[8*i:8*i+8]); got != exp {
			t.Errorf("random() call %d: exp %d, got %d", i, exp, got)
		}
	}
}

// Test_SeededRandom_Repeatable tests that the same seed gives the same
// values every time, and that a different seed gives different values.
func Test_SeededRandom_Repeatable(t *testing.T) {
	c := openSeededRandomConn(t)
	seedA := testSeed(0xa5)
	seedB := testSeed(0x5a)

	const query = `SELECT random(), randomblob(8)`
	mustSeedRandom(t, c, seedA)
	first := queryRow(t, c, query)
	for i := 0; i < 5; i++ {
		mustSeedRandom(t, c, seedA)
		if got := queryRow(t, c, query); !rowsEqual(got, first) {
			t.Fatalf("run %d: exp %v, got %v", i, first, got)
		}
	}

	mustSeedRandom(t, c, seedB)
	if got := queryRow(t, c, query); rowsEqual(got, first) {
		t.Fatalf("a different seed returned the same values: %v", got)
	}

	// Without a new seed the sequence continues, it does not restart.
	mustSeedRandom(t, c, seedA)
	queryRow(t, c, query)
	if got := queryRow(t, c, query); rowsEqual(got, first) {
		t.Fatalf("second statement under one seed repeated the first: %v", got)
	}

	// A second connection given the same seed returns the same values.
	c2 := openSeededRandomConn(t)
	mustSeedRandom(t, c2, seedA)
	if got := queryRow(t, c2, query); !rowsEqual(got, first) {
		t.Fatalf("second connection: exp %v, got %v", first, got)
	}
}

// Test_SeededRandom_BlockBoundaries tests that requests of any size, which
// start and end anywhere within a 64-byte keystream block, are taken from
// the stream in order with nothing skipped or repeated.
func Test_SeededRandom_BlockBoundaries(t *testing.T) {
	c := openSeededRandomConn(t)
	seed := testSeed(0x42)

	sizes := []int{1, 7, 56, 64, 1, 63, 65, 128, 3, 200, 64, 64, 5, 59, 1000}
	total := 0
	for _, n := range sizes {
		total += n
	}

	mustSeedRandom(t, c, seed)
	whole := queryBlob(t, c, `SELECT randomblob(?)`, int64(total))
	if len(whole) != total {
		t.Fatalf("exp %d bytes, got %d", total, len(whole))
	}

	mustSeedRandom(t, c, seed)
	var pieces []byte
	for _, n := range sizes {
		b := queryBlob(t, c, `SELECT randomblob(?)`, int64(n))
		if len(b) != n {
			t.Fatalf("randomblob(%d) returned %d bytes", n, len(b))
		}
		pieces = append(pieces, b...)
	}
	if !bytes.Equal(pieces, whole) {
		t.Fatalf("pieces differ from the stream read in one request")
	}

	// random() takes its 8 bytes from the same stream.
	mustSeedRandom(t, c, seed)
	row := queryRow(t, c, `SELECT randomblob(60), random(), randomblob(4)`)
	if !bytes.Equal(row[0].([]byte), whole[:60]) || !bytes.Equal(row[2].([]byte), whole[68:72]) {
		t.Fatalf("blobs either side of random() are not at the expected offsets")
	}
	if got, exp := row[1].(int64), seededRandomInt(whole[60:68]); got != exp {
		t.Fatalf("random() across a block boundary: exp %d, got %d", exp, got)
	}
}

// Test_SeededRandom_ManyRows tests a statement which calls the functions
// once per row.
func Test_SeededRandom_ManyRows(t *testing.T) {
	c := openSeededRandomConn(t)
	seed := testSeed(0x17)
	mustExec(t, c, `CREATE TABLE src (id INTEGER PRIMARY KEY)`)
	mustExec(t, c, `INSERT INTO src VALUES (1), (2), (3), (4)`)
	mustExec(t, c, `CREATE TABLE dst (id INTEGER PRIMARY KEY, r INTEGER, b BLOB)`)

	load := func() [][]driver.Value {
		mustExec(t, c, `DELETE FROM dst`)
		mustSeedRandom(t, c, seed)
		mustExec(t, c, `INSERT INTO dst SELECT id, random(), randomblob(16) FROM src ORDER BY id`)
		return queryRows(t, c, `SELECT r, b FROM dst ORDER BY id`)
	}

	first := load()
	if len(first) != 4 {
		t.Fatalf("exp 4 rows, got %d", len(first))
	}
	seen := make(map[string]bool)
	for _, row := range first {
		key := hex.EncodeToString(row[1].([]byte))
		if seen[key] {
			t.Fatalf("two rows were given the same blob %s", key)
		}
		seen[key] = true
	}
	second := load()
	for i := range first {
		if !rowsEqual(first[i], second[i]) {
			t.Fatalf("row %d: exp %v, got %v", i, first[i], second[i])
		}
	}
}

// Test_SeededRandom_Schema tests that expressions stored in the schema see
// the seeded values, including when trusted_schema is off, which bars
// functions not marked as innocuous from being used there.
func Test_SeededRandom_Schema(t *testing.T) {
	c := openSeededRandomConn(t)
	seed := testSeed(0x99)
	for _, stmt := range []string{
		`PRAGMA trusted_schema=OFF`,
		`CREATE TABLE foo (id INTEGER PRIMARY KEY, token BLOB DEFAULT (randomblob(16)), r INTEGER DEFAULT (random()))`,
		`CREATE TABLE audit (id INTEGER, nonce BLOB)`,
		`CREATE TRIGGER foo_ai AFTER INSERT ON foo BEGIN INSERT INTO audit VALUES (new.id, randomblob(8)); END`,
		`CREATE VIEW foo_v AS SELECT id, randomblob(4) AS b FROM foo`,
	} {
		mustExec(t, c, stmt)
	}

	insert := func(id int64) []driver.Value {
		mustSeedRandom(t, c, seed)
		mustExec(t, c, `INSERT INTO foo (id) VALUES (?)`, id)
		row := queryRow(t, c, `SELECT token, r FROM foo WHERE id=?`, id)
		return append(row, queryRow(t, c, `SELECT nonce FROM audit WHERE id=?`, id)...)
	}
	first, second := insert(1), insert(2)
	if !rowsEqual(first, second) {
		t.Fatalf("exp %v, got %v", first, second)
	}
	if n := len(first[0].([]byte)); n != 16 {
		t.Fatalf("exp a 16-byte default, got %d bytes", n)
	}

	mustSeedRandom(t, c, seed)
	v1 := queryBlob(t, c, `SELECT b FROM foo_v WHERE id=1`)
	mustSeedRandom(t, c, seed)
	v2 := queryBlob(t, c, `SELECT b FROM foo_v WHERE id=1`)
	if !bytes.Equal(v1, v2) {
		t.Fatalf("view: exp %x, got %x", v1, v2)
	}
}

// Test_SeededRandom_Unseeded tests that without a seed the functions return
// real random values, both before any seed is set and after it is removed.
func Test_SeededRandom_Unseeded(t *testing.T) {
	c := openSeededRandomConn(t)

	mustBeRandom := func(when string) {
		t.Helper()
		a := queryRow(t, c, `SELECT random(), randomblob(16)`)
		b := queryRow(t, c, `SELECT random(), randomblob(16)`)
		if a[0] == b[0] || bytes.Equal(a[1].([]byte), b[1].([]byte)) {
			t.Fatalf("%s: values repeated: %v, %v", when, a, b)
		}
		if n := len(a[1].([]byte)); n != 16 {
			t.Fatalf("%s: exp 16 bytes, got %d", when, n)
		}
	}

	mustBeRandom("before seeding")
	if err := c.UnseedRandom(); err != nil {
		t.Fatalf("failed to unseed when not seeded: %s", err)
	}
	mustBeRandom("after unseeding when not seeded")

	var seed [RandomSeedSize]byte
	mustSeedRandom(t, c, seed)
	seeded := queryBlob(t, c, `SELECT randomblob(16)`)
	if err := c.UnseedRandom(); err != nil {
		t.Fatalf("failed to unseed: %s", err)
	}
	mustBeRandom("after unseeding")
	if got := queryBlob(t, c, `SELECT randomblob(16)`); bytes.Equal(got, seeded) {
		t.Fatalf("unseeded value is the seeded value")
	}
}

// Test_SeededRandom_BlobLength tests the lengths randomblob() accepts.
func Test_SeededRandom_BlobLength(t *testing.T) {
	c := openSeededRandomConn(t)
	var seed [RandomSeedSize]byte
	stream := mustDecodeHex(t, chachaZeroKeyBlock0)

	for _, seeded := range []bool{true, false} {
		for _, arg := range []driver.Value{int64(0), int64(-1), int64(math.MinInt64), nil, "x"} {
			if seeded {
				mustSeedRandom(t, c, seed)
			} else if err := c.UnseedRandom(); err != nil {
				t.Fatalf("failed to unseed: %s", err)
			}
			got := queryBlob(t, c, `SELECT randomblob(?)`, arg)
			if len(got) != 1 {
				t.Errorf("seeded=%v randomblob(%v): exp 1 byte, got %d", seeded, arg, len(got))
			}
			if seeded && got[0] != stream[0] {
				t.Errorf("randomblob(%v): exp %x, got %x", arg, stream[0], got[0])
			}
		}

		// Beyond the length limit, which is 1,000,000,000 by default.
		for _, n := range []int64{1000000001, math.MaxInt64} {
			rows, err := c.Query(`SELECT randomblob(?)`, []driver.Value{n})
			if err == nil {
				err = rows.Next(make([]driver.Value, 1))
				rows.Close()
			}
			if !errors.Is(err, ErrTooBig) {
				t.Errorf("seeded=%v randomblob(%d): exp ErrTooBig, got %v", seeded, n, err)
			}
		}
	}

	// A large blob is taken from the stream like any other.
	const size = 1 << 20
	mustSeedRandom(t, c, seed)
	big := queryBlob(t, c, `SELECT randomblob(?)`, int64(size))
	if len(big) != size {
		t.Fatalf("exp %d bytes, got %d", size, len(big))
	}
	if !bytes.Equal(big[:64], stream) {
		t.Fatalf("large blob does not start with the first keystream block")
	}
}

// Test_SeededRandom_NotRegistered tests a connection on which the functions
// have not been registered.
func Test_SeededRandom_NotRegistered(t *testing.T) {
	c := openAttachAuthorizerConn(t, ":memory:")
	var seed [RandomSeedSize]byte

	if err := c.SeedRandom(seed); !errors.Is(err, errSeededRandomNotRegistered) {
		t.Fatalf("SeedRandom: exp not registered, got %v", err)
	}
	if err := c.UnseedRandom(); !errors.Is(err, errSeededRandomNotRegistered) {
		t.Fatalf("UnseedRandom: exp not registered, got %v", err)
	}
	// The built-in functions are untouched.
	a := queryBlob(t, c, `SELECT randomblob(16)`)
	b := queryBlob(t, c, `SELECT randomblob(16)`)
	if len(a) != 16 || bytes.Equal(a, b) {
		t.Fatalf("built-in randomblob() returned %x then %x", a, b)
	}
}

func Test_SeededRandom_RegisterNoMem(t *testing.T) {
	// The hard heap limit applies to the whole process and cannot be raised
	// with SQL. Run this test in a child so it has its own SQLite allocator.
	const child = "SQLITE3_TEST_SEEDED_RANDOM_NOMEM"
	if os.Getenv(child) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^Test_SeededRandom_RegisterNoMem$")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child process: %v\n%s", err, out)
		}
		return
	}

	c := openAttachAuthorizerConn(t, ":memory:")
	limiter := openAttachAuthorizerConn(t, ":memory:")
	// Set the limit on a separate connection to leave c's error code alone.
	// SQLite can hit the new limit while finishing the PRAGMA itself.
	if _, err := limiter.Exec("PRAGMA hard_heap_limit=1", nil); err != nil && !errors.Is(err, ErrNomem) {
		t.Fatal(err)
	}
	if err := c.RegisterSeededRandom(); !errors.Is(err, ErrNomem) {
		t.Fatalf("RegisterSeededRandom: want ErrNomem, got %v", err)
	}
}

// Test_SeededRandom_RegisterAgain tests that registering a second time keeps
// the seed and the position in the stream, and that it restores a function
// which has since been replaced.
func Test_SeededRandom_RegisterAgain(t *testing.T) {
	c := openSeededRandomConn(t)
	stream := mustDecodeHex(t, chachaZeroKeyBlock0)
	mustSeedRandom(t, c, [RandomSeedSize]byte{})

	if got := queryBlob(t, c, `SELECT randomblob(8)`); !bytes.Equal(got, stream[:8]) {
		t.Fatalf("exp %x, got %x", stream[:8], got)
	}
	if err := c.RegisterSeededRandom(); err != nil {
		t.Fatalf("failed to register again: %s", err)
	}
	if got := queryBlob(t, c, `SELECT randomblob(8)`); !bytes.Equal(got, stream[8:16]) {
		t.Fatalf("after registering again: exp %x, got %x", stream[8:16], got)
	}

	if err := c.RegisterFunc("randomblob", func(n int64) []byte { return []byte("replaced") }, false); err != nil {
		t.Fatalf("failed to replace randomblob: %s", err)
	}
	if got := queryBlob(t, c, `SELECT randomblob(8)`); string(got) != "replaced" {
		t.Fatalf("exp the replacement to be called, got %x", got)
	}
	// random() still works, and still reads the stream.
	if got, exp := queryRow(t, c, `SELECT random()`)[0].(int64), seededRandomInt(stream[16:24]); got != exp {
		t.Fatalf("random(): exp %d, got %d", exp, got)
	}
	if err := c.RegisterSeededRandom(); err != nil {
		t.Fatalf("failed to register a third time: %s", err)
	}
	if got := queryBlob(t, c, `SELECT randomblob(8)`); !bytes.Equal(got, stream[24:32]) {
		t.Fatalf("after restoring: exp %x, got %x", stream[24:32], got)
	}
}

// Test_SeededRandom_Closed tests that every method reports a closed
// connection.
func Test_SeededRandom_Closed(t *testing.T) {
	conn, err := (&SQLiteDriver{}).Open(":memory:")
	if err != nil {
		t.Fatalf("failed to open database: %s", err)
	}
	c := conn.(*SQLiteConn)
	if err := c.RegisterSeededRandom(); err != nil {
		t.Fatalf("failed to register: %s", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("failed to close: %s", err)
	}

	if err := c.RegisterSeededRandom(); !errors.Is(err, errConnClosed) {
		t.Errorf("RegisterSeededRandom: exp closed, got %v", err)
	}
	if err := c.SeedRandom([RandomSeedSize]byte{}); !errors.Is(err, errConnClosed) {
		t.Errorf("SeedRandom: exp closed, got %v", err)
	}
	if err := c.UnseedRandom(); !errors.Is(err, errConnClosed) {
		t.Errorf("UnseedRandom: exp closed, got %v", err)
	}
}

// openSeededRandomConn opens an in-memory database with the seeded random
// functions registered, and closes it when the test completes.
func openSeededRandomConn(t *testing.T) *SQLiteConn {
	t.Helper()
	c := openAttachAuthorizerConn(t, ":memory:")
	if err := c.RegisterSeededRandom(); err != nil {
		t.Fatalf("failed to register seeded random functions: %s", err)
	}
	return c
}

// testSeed returns a seed in which every byte is b.
func testSeed(b byte) [RandomSeedSize]byte {
	var seed [RandomSeedSize]byte
	for i := range seed {
		seed[i] = b
	}
	return seed
}

func mustSeedRandom(t *testing.T, c *SQLiteConn, seed [RandomSeedSize]byte) {
	t.Helper()
	if err := c.SeedRandom(seed); err != nil {
		t.Fatalf("failed to seed: %s", err)
	}
}

// seededRandomInt returns the value random() makes of 8 bytes of keystream.
func seededRandomInt(b []byte) int64 {
	r := int64(binary.LittleEndian.Uint64(b))
	if r < 0 {
		r = -(r & math.MaxInt64)
	}
	return r
}

func mustDecodeHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("failed to decode hex: %s", err)
	}
	return b
}

// queryRows returns every row of the result of the query.
func queryRows(t *testing.T, c *SQLiteConn, query string, args ...driver.Value) [][]driver.Value {
	t.Helper()
	rows, err := c.Query(query, args)
	if err != nil {
		t.Fatalf("failed to query %q: %s", query, err)
	}
	defer rows.Close()
	var out [][]driver.Value
	for {
		dest := make([]driver.Value, len(rows.Columns()))
		if err := rows.Next(dest); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatalf("failed to read row of %q: %s", query, err)
		}
		// A blob may refer to memory which SQLite reuses for the next row.
		for i, v := range dest {
			if b, ok := v.([]byte); ok {
				dest[i] = append([]byte(nil), b...)
			}
		}
		out = append(out, dest)
	}
}

// queryRow returns the only row of the result of the query.
func queryRow(t *testing.T, c *SQLiteConn, query string, args ...driver.Value) []driver.Value {
	t.Helper()
	rows := queryRows(t, c, query, args...)
	if len(rows) != 1 {
		t.Fatalf("%q: exp 1 row, got %d", query, len(rows))
	}
	return rows[0]
}

// queryBlob returns the only value of the result of the query, a blob.
func queryBlob(t *testing.T, c *SQLiteConn, query string, args ...driver.Value) []byte {
	t.Helper()
	row := queryRow(t, c, query, args...)
	b, ok := row[0].([]byte)
	if !ok {
		t.Fatalf("%q: exp a blob, got %T", query, row[0])
	}
	return b
}

func rowsEqual(a, b []driver.Value) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ab, aok := a[i].([]byte)
		bb, bok := b[i].([]byte)
		if aok != bok {
			return false
		}
		if aok {
			if !bytes.Equal(ab, bb) {
				return false
			}
		} else if a[i] != b[i] {
			return false
		}
	}
	return true
}
