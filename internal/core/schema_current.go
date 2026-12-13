package core

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// SchemaObject describes a persistent object owned by a schema domain.
// Objects appear in creation order, with table declarations before indexes.
type SchemaObject struct {
	Type, Name, Table, SQL string
}

// EnsureCurrentSchema initializes an absent domain and validates the exact
// current definitions. A previously stamped domain never runs creation SQL.
func (s *Store) EnsureCurrentSchema(ctx context.Context, domain string, current int, objects []SchemaObject, match func(string, string) bool, validate func(context.Context, *sql.Conn) error) error {
	return s.EnsureCurrentSchemaWithInstall(ctx, domain, current, objects, match, nil, validate)
}

// EnsureCurrentSchemaWithInstall runs install only for an absent domain, with
// its objects already present but its version not yet committed.
func (s *Store) EnsureCurrentSchemaWithInstall(ctx context.Context, domain string, current int, objects []SchemaObject, match func(string, string) bool, install, validate func(context.Context, *sql.Conn) error) error {
	return s.withSchemaTransaction(ctx, func(ctx context.Context, conn *sql.Conn, checkTransaction func() error) error {
		key := "schema:" + domain
		version, err := readDomainSchemaVersion(ctx, conn, key, current)
		if err != nil {
			return err
		}
		switch version {
		case 0:
			for _, object := range objects {
				var existing string
				err := conn.QueryRowContext(ctx, "SELECT name FROM sqlite_schema WHERE name=? COLLATE NOCASE", object.Name).Scan(&existing)
				if !errors.Is(err, sql.ErrNoRows) {
					if err == nil {
						return Fail("schema_invalid", "An unstamped "+domain+" schema already has storage objects.", 500)
					}
					return storageError(err)
				}
			}
			for _, object := range objects {
				if _, err := conn.ExecContext(ctx, object.SQL); err != nil {
					return storageError(err)
				}
			}
			if install != nil {
				if err := install(ctx, conn); err != nil {
					return NormalizeStorageError(err)
				}
			}
			if _, err := conn.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES(?,?)", key, strconv.Itoa(current)); err != nil {
				return storageError(err)
			}
		case current:
		default:
			return Fail("schema_unsupported", "The "+domain+" schema is older than this service supports.", 500)
		}
		if err := ValidateSchemaObjects(ctx, conn, domain, objects, match); err != nil {
			return err
		}
		if validate != nil {
			if err := validate(ctx, conn); err != nil {
				return NormalizeStorageError(err)
			}
		}
		return checkTransaction()
	})
}

// ValidateSchemaObjects checks an authored inventory without modifying it.
// Other domains can own additional indexes on these tables, so callers with a
// complete database inventory also validate objects outside this domain.
func ValidateSchemaObjects(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, domain string, objects []SchemaObject, match func(string, string) bool) error {
	for _, object := range objects {
		var name, kind, table string
		var ddl sql.NullString
		var count int
		err := q.QueryRowContext(ctx, `SELECT name,type,tbl_name,
		CASE WHEN length(CAST(sql AS BLOB)) <= 16384 THEN sql END, count(*) OVER ()
		FROM sqlite_schema WHERE name=? COLLATE NOCASE`, object.Name).Scan(&name, &kind, &table, &ddl, &count)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return storageError(err)
		}
		if err != nil || count != 1 || name != object.Name || kind != object.Type ||
			table != object.Table || !ddl.Valid || !match(ddl.String, strings.TrimSuffix(object.SQL, ";")) {
			return Fail("schema_invalid", "The "+domain+" schema has an incompatible "+object.Name+" definition.", 500)
		}
	}
	return nil
}

func exactSchemaDDL(stored, expected string) bool { return stored == expected }
