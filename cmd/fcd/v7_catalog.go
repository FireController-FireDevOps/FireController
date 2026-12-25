package main

import (
	"context"
	"database/sql"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func applyV7Catalog(ctx context.Context, tx *sql.Tx, template catalogReader, source, target []catalogObject) error {
	before, after := catalogByName(source), catalogByName(target)
	if err := reviews.ProveInstalledV7RetirementOwners(ctx, tx); err != nil {
		return err
	}
	rebuild := make(map[string][]string)
	for _, old := range source {
		if old.kind != "table" {
			continue
		}
		next, found := after[old.name]
		if !found || next.kind != "table" {
			return v7Invalid("A v7 table has no destination in the current catalog.")
		}
		if old.ddl == next.ddl {
			continue
		}
		columns, err := v7WritableColumns(ctx, tx, old.name)
		if err != nil {
			return err
		}
		nextColumns, err := v7WritableColumns(ctx, template, next.name)
		if err != nil {
			return err
		}
		allowed := make(map[string]bool, len(nextColumns))
		for _, column := range nextColumns {
			allowed[column] = true
		}
		for _, column := range columns {
			if !allowed[column] {
				return v7Invalid("A retained v7 column has no writable destination.")
			}
		}
		rebuild[old.name] = columns
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE v7_preserved_sequences AS SELECT name,seq FROM main.sqlite_sequence`); err != nil {
		return err
	}

	// Keep source objects in use until every writable column has a target.
	// Run the copy with foreign keys disabled on this one connection, then
	// validate all relationships before committing, including untouched rows.
	for _, old := range source {
		next, found := after[old.name]
		if old.kind == "table" || old.kind == "index" && found && old == next {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DROP "+old.kind+" main."+schemaIdent(old.name)); err != nil {
			return err
		}
	}
	for _, old := range source {
		columns, changed := rebuild[old.name]
		if !changed {
			continue
		}
		name := schemaIdent(old.name)
		copiedColumns := joinSchemaIdents(columns)
		columnList, sourceValues := copiedColumns, copiedColumns
		if old.name == "connector_event_subscriptions" {
			// The predecessor has no creation epoch or pending delivery. Give
			// each retained row its own epoch and let the current defaults
			// start delivery at the unchanged acknowledged cursor.
			columnList += ",creation_id"
			sourceValues += ",'v7:' || id"
		}
		if old.name == "review_retired_versions" {
			columnList += ",delivery_owned"
			sourceValues += `,(SELECT delivery_owned FROM temp.v7_retirement_owners proof
				WHERE (proof.project_id,proof.number,proof.version_revision)
				=(source.project_id,source.number,source.version_revision))`
		}
		// The pinned source and target catalogs do not contain this scratch
		// table. Use the private database volume for the large retained copy,
		// not SQLite TEMP, which can spill into a small container /tmp mount.
		// The source, scratch, and rebuilt table still share one transaction.
		scratch, err := stageV7Table(ctx, tx, old.name, copiedColumns)
		if err != nil {
			return err
		}
		for _, statement := range []string{
			"DROP TABLE main." + name,
			after[old.name].ddl,
			"INSERT INTO main." + name + "(" + columnList + ") SELECT " + sourceValues + " FROM " + scratch + " AS source",
			"DROP TABLE " + scratch,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_active_queue_snapshots AS a
		SET snapshot_revision=(SELECT s.revision FROM review_snapshots s
			WHERE s.project_id=a.project_id AND s.snapshot_id=a.snapshot_id)`); err != nil {
		return err
	}
	// The target definition is authored by the current owners. Never execute
	// SQL definitions obtained from the installed database.
	for _, kind := range []string{"table", "view", "index", "trigger"} {
		for _, next := range target {
			if next.kind != kind {
				continue
			}
			old, found := before[next.name]
			if kind == "table" && found {
				continue
			}
			_, tableRebuilt := rebuild[next.table]
			if kind == "index" && found && old == next && !tableRebuilt {
				continue
			}
			if _, err := tx.ExecContext(ctx, next.ddl); err != nil {
				return err
			}
		}
	}
	for _, statement := range []string{
		`UPDATE main.sqlite_sequence
			SET seq=max(seq,(SELECT s.seq FROM temp.v7_preserved_sequences s WHERE s.name=sqlite_sequence.name))
			WHERE name IN (SELECT name FROM temp.v7_preserved_sequences)`,
		`INSERT INTO main.sqlite_sequence(name,seq) SELECT name,seq FROM temp.v7_preserved_sequences s
			WHERE NOT EXISTS(SELECT 1 FROM main.sqlite_sequence m WHERE m.name=s.name)`,
		`DROP TABLE temp.v7_preserved_sequences`,
		`DROP TABLE temp.v7_retirement_owners`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// stageV7Table stages only prevalidated column identifiers. It owns the
// database-volume destination and returns its qualified name for copy and drop.
func stageV7Table(ctx context.Context, tx *sql.Tx, source, columns string) (string, error) {
	scratch := "main." + schemaIdent("v7_copy_"+source)
	_, err := tx.ExecContext(ctx, "CREATE TABLE "+scratch+" AS SELECT "+columns+" FROM main."+schemaIdent(source))
	return scratch, err
}

func catalogByName(objects []catalogObject) map[string]catalogObject {
	out := make(map[string]catalogObject, len(objects))
	for _, object := range objects {
		out[object.name] = object
	}
	return out
}

func v7WritableColumns(ctx context.Context, q catalogReader, table string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM pragma_table_xinfo(?) WHERE hidden=0 ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var column string
		if err = rows.Scan(&column); err != nil {
			return nil, err
		}
		columns = append(columns, column)
	}
	return columns, rows.Err()
}

func joinSchemaIdents(columns []string) string {
	names := make([]string, 0, len(columns))
	for _, column := range columns {
		names = append(names, schemaIdent(column))
	}
	return strings.Join(names, ",")
}

func schemaIdent(name string) string {
	const quote = `"`
	return quote + strings.ReplaceAll(name, quote, quote+quote) + quote
}
