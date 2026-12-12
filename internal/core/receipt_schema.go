package core

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const receiptBeforeTimestamp = `(instance_id TEXT NOT NULL,principal_id TEXT NOT NULL,project_id TEXT NOT NULL,operation TEXT NOT NULL,target TEXT NOT NULL,key TEXT NOT NULL,fingerprint TEXT NOT NULL,response_json TEXT NOT NULL,`
const receiptTimestampDefinition = `created_at TEXT NOT NULL DEFAULT ''`
const receiptTimestampColumn = receiptTimestampDefinition + `,`
const maxRetainedReceiptDefinitionBytes = 16384
const receiptPrimaryKey = `PRIMARY KEY(instance_id,principal_id,project_id,operation,target,key))`
const receiptCurrentTable = `CREATE TABLE receipts` + receiptBeforeTimestamp + receiptTimestampColumn + receiptPrimaryKey

type receiptSchemaReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ValidateRetainedReceiptSchema pins both lookup and primary-key collations
// under the current receipt definition. SQLite's index metadata alone cannot
// establish the default collation of ordinary column comparisons.
func ValidateRetainedReceiptSchema(ctx context.Context, q receiptSchemaReader) error {
	var definition sql.NullString
	var indexesValid bool
	err := q.QueryRowContext(ctx, `SELECT
		CASE WHEN length(CAST(sql AS BLOB))<=? THEN sql END,
		NOT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='trigger' AND tbl_name='receipts' COLLATE NOCASE)
		AND NOT EXISTS(SELECT 1 FROM pragma_index_list('receipts') i
			WHERE (i."unique"=1 AND i.origin<>'pk') OR i.partial=1
			OR EXISTS(SELECT 1 FROM pragma_index_xinfo(i.name) WHERE key=1 AND
				(cid<0 OR coll IS NULL OR coll COLLATE NOCASE NOT IN ('BINARY','NOCASE','RTRIM'))))
		FROM sqlite_schema WHERE type='table' AND name='receipts' COLLATE NOCASE`, maxRetainedReceiptDefinitionBytes).Scan(&definition, &indexesValid)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return storageError(err)
	}
	if !definition.Valid || !indexesValid || !retainedReceiptDefinitionMatches(definition.String, receiptCurrentTable, maxCurrentDDLDecodedBytes) {
		return Fail("schema_invalid", "The retained receipt schema layout is invalid.", 500)
	}
	return nil
}

// BINARY is the default lookup collation. Allow explicitly declaring it once
// per column without permitting it elsewhere or changing the canonical key.
func retainedReceiptDefinitionMatches(definition, canonical string, decodedLimit int) bool {
	const identifiers = "RECEIPTS INSTANCE_ID PRINCIPAL_ID PROJECT_ID OPERATION TARGET KEY FINGERPRINT RESPONSE_JSON CREATED_AT BINARY"
	return retainedBinaryTextDefinitionMatches(definition, canonical, identifiers, decodedLimit)
}

func retainedBinaryTextDefinitionMatches(definition, canonical, identifiers string, decodedLimit int) bool {
	actual, ok := retainedSchemaTokensWithLimit(definition, identifiers, true, decodedLimit)
	if !ok {
		return false
	}
	want, ok := retainedSchemaTokens(canonical, identifiers)
	if !ok {
		return false
	}
	j := 0
	skipBinary := func() bool {
		if j+1 >= len(actual) || actual[j] != "COLLATE" || actual[j+1] != "BINARY" {
			return false
		}
		j += 2
		return true
	}
	explicit := false
	for i, token := range want {
		if j >= len(actual) || actual[j] != token {
			return false
		}
		j++
		switch {
		case token == "TEXT":
			explicit = skipBinary()
		case token == "NULL" && i >= 2 && want[i-1] == "NOT" && want[i-2] == "TEXT" && !explicit:
			skipBinary()
		}
	}
	return j == len(actual)
}

func sqliteASCIILower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
