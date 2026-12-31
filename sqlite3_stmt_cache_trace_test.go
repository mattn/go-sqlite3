// Copyright (C) 2019 Yasuhiro Matsumoto <mattn.jp@gmail.com>.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo && (sqlite_trace || trace)

package sqlite3

import (
	"context"
	"strings"
	"testing"
)

func TestStmtCacheWriteTrace(t *testing.T) {
	const ins = "INSERT INTO t VALUES(?)"
	for _, mode := range []string{"immediate", "prepare", "reuse"} {
		t.Run(mode, func(t *testing.T) {
			c := openStmtCacheConn(t, 8)
			mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
			switch mode {
			case "prepare":
				mustExecConn(t, c, "PRAGMA defer_foreign_keys=OFF")
			case "reuse":
				mustExecConn(t, c, "BEGIN; PRAGMA defer_foreign_keys=ON")
				mustExecConn(t, c, ins, 1)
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
			if mode != "reuse" {
				mustExecConn(t, c, ins, 1)
			}
			if mode == "immediate" {
				mustExecConn(t, c, ins, 2)
				if probes != 0 {
					t.Fatalf("got %d deferral queries, want 0", probes)
				}
				return
			}
			if _, err := c.ExecContext(context.Background(), ins, 2); probes == 0 || err == nil || !strings.Contains(err.Error(), "too many SQL variables") {
				t.Fatalf("probes=%d, INSERT: got %v, want too many SQL variables", probes, err)
			}
		})
	}
}
