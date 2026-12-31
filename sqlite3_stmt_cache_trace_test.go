// Copyright (C) 2019 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo && (sqlite_trace || trace)

package sqlite3

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestStmtCacheDisabledAfterFailedLoadExtension(t *testing.T) {
	c := openStmtCacheConn(t, 0)
	if err := c.Raw(func(raw any) error {
		conn := raw.(*SQLiteConn)
		if err := conn.LoadExtension(filepath.Join(t.TempDir(), "missing"), ""); err == nil {
			t.Fatal("loaded a missing extension")
		}
		return conn.SetTrace(&TraceConfig{EventMask: TraceStmt, Callback: func(info TraceInfo) int {
			if info.StmtOrTrigger == "PRAGMA defer_foreign_keys" {
				t.Error("unexpected deferral query with statement cache disabled")
			}
			return 0
		}})
	}); err != nil {
		t.Fatal(err)
	}
	mustExecConn(t, c, "SELECT ?", 1)
}

func TestStmtCacheWriteTrace(t *testing.T) {
	const ins = "INSERT INTO t VALUES(?)"
	for _, mode := range []string{"immediate", "prepare"} {
		t.Run(mode, func(t *testing.T) {
			c := openStmtCacheConn(t, 8)
			mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
			if mode == "prepare" {
				mustExecConn(t, c, "PRAGMA defer_foreign_keys=OFF")
			}
			probes := 0
			if err := c.Raw(func(raw any) error {
				conn := raw.(*SQLiteConn)
				if mode != "immediate" && !conn.stmtCacheEnabled {
					t.Skip("statement cache disabled on this SQLite runtime")
				}
				return conn.SetTrace(&TraceConfig{EventMask: TraceStmt, Callback: func(info TraceInfo) int {
					if info.StmtOrTrigger == "PRAGMA defer_foreign_keys" {
						probes++
						if probes == 1 && mode != "immediate" {
							conn.SetLimit(SQLITE_LIMIT_VARIABLE_NUMBER, 0)
						}
					}
					return 0
				}})
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "immediate" {
				mustExecConn(t, c, ins, 1)
				mustExecConn(t, c, ins, 2)
				if probes != 0 {
					t.Fatalf("got %d deferral queries, want 0", probes)
				}
				return
			}
			if _, err := c.ExecContext(context.Background(), ins, 1); probes == 0 || err == nil || !strings.Contains(err.Error(), "too many SQL variables") {
				t.Fatalf("probes=%d, INSERT: got %v, want too many SQL variables", probes, err)
			}
		})
	}
}

func TestStmtCacheCommitDuringDeferralProbe(t *testing.T) {
	for _, sql := range []string{"COMMIT", "COMMIT; BEGIN"} {
		t.Run(sql, func(t *testing.T) { testCommitDuringDeferralProbe(t, sql) })
	}
}

func testCommitDuringDeferralProbe(t *testing.T, sql string) {
	c := openStmtCacheConn(t, 8)
	mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(id INTEGER PRIMARY KEY,p REFERENCES t(id) ON DELETE RESTRICT)")
	mustExecConn(t, c, "BEGIN; PRAGMA defer_foreign_keys=ON")
	const del = "DELETE FROM t WHERE id >= ?"
	mustExecConn(t, c, del, 0)
	mustExecConn(t, c, "INSERT INTO t VALUES(1,NULL),(2,1)")
	committed := false
	if err := c.Raw(func(raw any) error {
		conn := raw.(*SQLiteConn)
		if !conn.stmtCacheEnabled {
			t.Skip("statement cache disabled on this SQLite runtime")
		}
		return conn.SetTrace(&TraceConfig{EventMask: TraceStmt, Callback: func(info TraceInfo) int {
			if !committed && info.StmtOrTrigger == "PRAGMA defer_foreign_keys" {
				committed = true
				if _, err := conn.Exec(sql, nil); err != nil {
					t.Error(err)
				}
			}
			return 0
		}})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(context.Background(), del, 0); !committed || err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("committed=%t, DELETE: got %v, want foreign key failure", committed, err)
	}
}
