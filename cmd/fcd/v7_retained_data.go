package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewqueueprojection"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func prepareV7RetainedData(ctx context.Context, tx *sql.Tx, template catalogReader) error {
	if err := convertV7QueueProjection(ctx, tx); err != nil {
		return err
	}
	if err := advanceV7DomainStamps(ctx, tx, template); err != nil {
		return err
	}
	var events, messages int64
	if err := tx.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT seq FROM sqlite_sequence WHERE name='events'),0),
		COALESCE((SELECT seq FROM sqlite_sequence WHERE name='inbox_messages'),0)`).Scan(&events, &messages); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_assignment_cutover(singleton,legacy_through_sequence) VALUES(1,?)`, events); err != nil {
		return err
	}
	if err := inbox.RecordInstalledV7AssignmentGaps(ctx, tx, events); err != nil {
		return err
	}
	if err := jobs.RecordInstalledV7ProgressBoundary(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)`,
		reviewexec.InstalledV7HostedCreditThroughKey, strconv.FormatInt(events, 10)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES (?,?),(?,?)
		ON CONFLICT(key) DO NOTHING`, inbox.NativeWorkerHandlingCutoverKey, strconv.FormatInt(events, 10),
		inbox.WorkerCreationCutoverKey, strconv.FormatInt(messages, 10)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO active_worker_display(project_id,id,name)
		SELECT w.project_id,w.id,w.name FROM workers w WHERE NOT EXISTS(
			SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`); err != nil {
		return err
	}
	if err := presentation.ValidateActiveWorkerDisplayRows(ctx, tx); err != nil {
		return err
	}
	if err := projectmap.BuildInstalledV7ImportWitnesses(ctx, tx); err != nil {
		return err
	}
	if err := reviewexec.BuildInstalledV7Policies(ctx, tx); err != nil {
		return err
	}
	if err := reviewexec.RebuildInstalledV7ComparisonProofs(ctx, tx); err != nil {
		return err
	}
	return reviews.BuildInstalledV7Projections(ctx, tx)
}

func advanceV7DomainStamps(ctx context.Context, tx *sql.Tx, template catalogReader) error {
	current, err := readCutoverStamps(ctx, template)
	if err != nil {
		return err
	}
	prior, err := readCutoverStamps(ctx, tx)
	if err != nil {
		return err
	}
	for key := range prior {
		if _, carried := current[key]; carried {
			continue
		}
		switch key {
		case "schema:credential_labels", "schema:project_archives", "schema:project_watched_branches":
			// These exact v7 tables now belong to the base catalog.
			if _, err = tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, key); err != nil {
				return err
			}
		default:
			return v7Invalid("A v7 domain stamp has no current catalog owner.")
		}
	}
	// The fresh target template installs the new feed domain but has no
	// retained authored summaries to project. Its stamp suppresses ordinary
	// startup installation, so run the same history backfill in this cutover
	// transaction before advancing the stamp.
	const changesStamp = "schema:" + jobs.JobChangesDomain
	if _, installed := current[changesStamp]; installed {
		if _, retained := prior[changesStamp]; !retained {
			if _, err = tx.ExecContext(ctx, jobs.JobChangesStep[1]); err != nil {
				return err
			}
		}
	}
	for key, value := range current {
		if _, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE metadata.value<>excluded.value`, key, value); err != nil {
			return err
		}
	}
	return nil
}

func readCutoverStamps(ctx context.Context, q catalogReader) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT key,value FROM metadata WHERE key LIKE 'schema:%' ORDER BY key LIMIT 129`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stamps := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		if len(stamps) >= 128 {
			return nil, v7Invalid("The v7 catalog has too many domain stamps.")
		}
		stamps[key] = value
	}
	return stamps, rows.Err()
}

type v7QueueVersion struct {
	project, id string
	count       int
	gcPending   bool
}

func convertV7QueueProjection(ctx context.Context, tx *sql.Tx) error {
	var linkedRetired bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_active_queue_snapshots s
		JOIN review_active_queue_versions v ON v.project_id=s.project_id AND v.id=s.version_id WHERE v.gc_pending=1)`).Scan(&linkedRetired); err != nil {
		return err
	}
	if linkedRetired {
		return v7Invalid("A retained v7 queue snapshot references a version pending collection.")
	}
	var last v7QueueVersion
	for {
		versions, err := readV7QueueVersionBatch(ctx, tx, last)
		if err != nil || len(versions) == 0 {
			return err
		}
		for _, version := range versions {
			if err = convertV7QueueVersion(ctx, tx, version); err != nil {
				return err
			}
			last = version
		}
	}
}

func readV7QueueVersionBatch(ctx context.Context, tx *sql.Tx, last v7QueueVersion) ([]v7QueueVersion, error) {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,id,member_count,gc_pending FROM review_active_queue_versions
		WHERE (project_id,id)>(?,?) ORDER BY project_id,id LIMIT 64`, last.project, last.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := make([]v7QueueVersion, 0, 64)
	for rows.Next() {
		var v v7QueueVersion
		if err = rows.Scan(&v.project, &v.id, &v.count, &v.gcPending); err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	return versions, rows.Err()
}

func convertV7QueueVersion(ctx context.Context, tx *sql.Tx, v v7QueueVersion) error {
	if !v.gcPending {
		pairs, err := readV7QueuePositions(ctx, tx, v)
		if err != nil {
			return err
		}
		tree := reviewqueueprojection.SQLTree{Context: ctx, Project: v.project, Query: tx, Writer: tx}
		root, err := reviewqueueprojection.BuildTree(ctx, tree, reviewqueueprojection.NodeID{}, pairs)
		if err != nil {
			return err
		}
		if err = tree.PutRoot(v.id, root); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_active_queue_positions WHERE project_id=? AND version_id=?`, v.project, v.id); err != nil {
		return err
	}
	if v.gcPending {
		_, err := tx.ExecContext(ctx, `DELETE FROM review_active_queue_versions WHERE project_id=? AND id=? AND gc_pending=1`, v.project, v.id)
		return err
	}
	return nil
}

func readV7QueuePositions(ctx context.Context, tx *sql.Tx, v v7QueueVersion) ([]reviewqueueprojection.Pair, error) {
	if v.count < 0 {
		return nil, v7Invalid("A retained v7 queue version has a negative member count.")
	}
	rows, err := tx.QueryContext(ctx, `SELECT position,number FROM review_active_queue_positions
		WHERE project_id=? AND version_id=? ORDER BY position`, v.project, v.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pairs := make([]reviewqueueprojection.Pair, 0, min(v.count, 4096))
	for rows.Next() {
		var p reviewqueueprojection.Pair
		if err = rows.Scan(&p.Position, &p.Number); err != nil {
			return nil, err
		}
		if len(pairs) >= v.count {
			return nil, v7Invalid("A retained v7 queue version has more positions than its member count.")
		}
		pairs = append(pairs, p)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(pairs) != v.count {
		return nil, v7Invalid("A retained v7 queue version has missing positions.")
	}
	encoded, err := json.Marshal(pairs)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(encoded)
	if hex.EncodeToString(digest[:]) != v.id {
		return nil, v7Invalid("A retained v7 queue version does not match its original positions.")
	}
	return pairs, nil
}
