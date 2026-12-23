package fixturestore

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"reflect"
	"testing"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"
)

// PagesRead counts the database pages a read visits on the store's one
// connection. Unlike elapsed time, it is the same on every machine.
func PagesRead(t testing.TB, db *sql.DB, read func()) int32 {
	t.Helper()
	count := func() (total int32) {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err = conn.Raw(func(raw any) error {
			c := reflect.ValueOf(raw).Elem()
			tls := (*libc.TLS)(c.FieldByName("tls").UnsafePointer())
			values := tls.Alloc(8)
			defer tls.Free(8)
			for _, status := range []int32{sqlite3.SQLITE_DBSTATUS_CACHE_HIT, sqlite3.SQLITE_DBSTATUS_CACHE_MISS} {
				if code := sqlite3.Xsqlite3_db_status(tls, uintptr(c.FieldByName("db").Uint()), status, values, values+4, 0); code != sqlite3.SQLITE_OK {
					return fmt.Errorf("sqlite status %d", code)
				}
				total += int32(binary.NativeEndian.Uint32(libc.GoBytes(values, 4)))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return total
	}
	before := count()
	read()
	return count() - before
}
