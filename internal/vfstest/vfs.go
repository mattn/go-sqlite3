// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

//go:build cgo
// +build cgo

// Package vfstest provides C fixtures for testing VFS wrappers. Go test files
// cannot import C directly.
package vfstest

/*
#include "../../sqlite3-binding.h"
#include <stdlib.h>

typedef struct testVfs {
  sqlite3_vfs base;
  sqlite3_vfs *orig;
} testVfs;

// Modern VFSes may omit xCurrentTime. Supply it when simulating version 1.
static int testCurrentTime(sqlite3_vfs *p, double *now) {
  sqlite3_vfs *orig = ((testVfs*)p)->orig;
  if (orig->iVersion >= 2 && orig->xCurrentTimeInt64) {
    sqlite3_int64 ms = 0;
    int rc = orig->xCurrentTimeInt64(orig, &ms);
    *now = ms / 86400000.0;
    return rc;
  }
  return orig->xCurrentTime(orig, now);
}

static unsigned int optionalCallbacks(sqlite3_vfs *v) {
  unsigned int mask = 0;
  if (v->xDlOpen) mask |= 1;
  if (v->xDlError) mask |= 2;
  if (v->xDlSym) mask |= 4;
  if (v->xDlClose) mask |= 8;
  if (v->xGetLastError) mask |= 16;
  if (v->iVersion >= 3) {
    if (v->xSetSystemCall) mask |= 32;
    if (v->xGetSystemCall) mask |= 64;
    if (v->xNextSystemCall) mask |= 128;
  }
  return mask;
}

static int registerTestVfs(int version, int omitOptional, testVfs **out) {
  int rc = sqlite3_initialize();
  if (rc != SQLITE_OK) return rc;
  testVfs *v = (testVfs*)malloc(sizeof(testVfs));
  if (!v) return SQLITE_NOMEM;
  v->orig = sqlite3_vfs_find(0);
  if (!v->orig) {
    free(v);
    return SQLITE_ERROR;
  }
  v->base = *v->orig;
  v->base.iVersion = version;
  v->base.zName = "clock-vfs-test-parent";
  v->base.pNext = 0;
  v->base.xCurrentTime = testCurrentTime;
  if (omitOptional) {
    v->base.xDlOpen = 0;
    v->base.xDlError = 0;
    v->base.xDlSym = 0;
    v->base.xDlClose = 0;
    v->base.xGetLastError = 0;
    v->base.xSetSystemCall = 0;
    v->base.xGetSystemCall = 0;
    v->base.xNextSystemCall = 0;
  }
  rc = sqlite3_vfs_register(&v->base, 1);
  if (rc != SQLITE_OK) {
    free(v);
    return rc;
  }
  *out = v;
  return SQLITE_OK;
}

static void unregisterTestVfs(testVfs *v) {
  sqlite3_vfs_register(v->orig, 1);
  sqlite3_vfs_unregister(&v->base);
  free(v);
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// RegisterDefault installs a copy of the default VFS with the requested
// version and optionally removes its optional callbacks. The caller must close
// all connections and wrappers using it before calling restore. Tests using
// this fixture must not run in parallel because the default VFS is global.
func RegisterDefault(version int, omitOptional bool) (restore func(), callbacks uint32, err error) {
	var omit C.int
	if omitOptional {
		omit = 1
	}
	var v *C.testVfs
	if rc := C.registerTestVfs(C.int(version), omit, &v); rc != C.SQLITE_OK {
		return nil, 0, fmt.Errorf("register test VFS: SQLite error %d", int(rc))
	}
	return func() { C.unregisterTestVfs(v) }, uint32(C.optionalCallbacks(&v.base)), nil
}

// OptionalCallbacks returns a bitmask of the optional methods advertised by
// the named VFS, or an error if the VFS is not registered.
func OptionalCallbacks(name string) (uint32, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	v := C.sqlite3_vfs_find(cname)
	if v == nil {
		return 0, fmt.Errorf("VFS %q is not registered", name)
	}
	return uint32(C.optionalCallbacks(v)), nil
}
