//go:build sqlite_geopoly && !libsqlite3

package sqlite3

/*
#cgo CFLAGS: -DSQLITE_ENABLE_GEOPOLY
*/
import "C"
