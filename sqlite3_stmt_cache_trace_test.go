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
	for _, tc := range []struct {
		name  string
		reuse bool
		want  string
	}{
		{"limit at prepare", false, "too many SQL variables"},
		{"limit at reuse", true, "too many SQL variables"},
		{"pragma at prepare", false, "CHECK constraint failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := openStmtCacheConn(t, 8)
			mustExecConn(t, c, "PRAGMA foreign_keys=ON; PRAGMA defer_foreign_keys=OFF; PRAGMA ignore_check_constraints=ON; CREATE TABLE t(x CHECK(x<0))")
			const ins = "INSERT INTO t VALUES(?)"
			if tc.reuse {
				mustExecConn(t, c, "BEGIN; PRAGMA defer_foreign_keys=ON")
				mustExecConn(t, c, ins, 1)
			}
			changed := false
			if err := c.Raw(func(raw any) error {
				conn := raw.(*SQLiteConn)
				return conn.SetTrace(&TraceConfig{EventMask: TraceStmt, Callback: func(info TraceInfo) int {
					if changed || info.StmtOrTrigger != "PRAGMA defer_foreign_keys" {
						return 0
					}
					changed = true
					if tc.want == "too many SQL variables" {
						conn.SetLimit(SQLITE_LIMIT_VARIABLE_NUMBER, 0)
					} else {
						stmt, err := conn.Prepare("PRAGMA ignore_check_constraints=OFF")
						if err != nil {
							t.Error(err)
						} else if err := stmt.Close(); err != nil {
							t.Error(err)
						}
					}
					return 0
				}})
			}); err != nil {
				t.Fatal(err)
			}
			if !tc.reuse {
				mustExecConn(t, c, ins, 1)
			}
			if _, err := c.ExecContext(context.Background(), ins, 2); !changed || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("changed=%t, INSERT: got %v, want %s", changed, err, tc.want)
			}
		})
	}
}

func TestStmtCacheImmediateTrace(t *testing.T) {
	c := openStmtCacheConn(t, 8)
	mustExecConn(t, c, "PRAGMA foreign_keys=ON; CREATE TABLE t(x)")
	probes := 0
	if err := c.Raw(func(raw any) error {
		return raw.(*SQLiteConn).SetTrace(&TraceConfig{EventMask: TraceStmt, Callback: func(info TraceInfo) int {
			if info.StmtOrTrigger == "PRAGMA defer_foreign_keys" {
				probes++
			}
			return 0
		}})
	}); err != nil {
		t.Fatal(err)
	}
	mustExecConn(t, c, "INSERT INTO t VALUES(?)", 1)
	mustExecConn(t, c, "UPDATE t SET x=?", 2)
	mustExecConn(t, c, "DELETE FROM t WHERE x=?", 2)
	if probes != 0 {
		t.Fatalf("got %d deferral queries, want 0", probes)
	}
}
