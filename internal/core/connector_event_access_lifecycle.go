package core

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

// This is the persisted counterpart of currentConnectorAccess for an Events
// subscription s. It uses final effective read authority, not a transient
// intermediate roster or the token currently carrying that credential.
const connectorEventLiveRead = `EXISTS (
	SELECT 1 FROM connector_credentials b
	JOIN grants g ON (g.credential_id,g.project_id)=(b.credential_id,b.project_id)
	JOIN credentials c ON c.id=b.credential_id
	JOIN workers w ON (w.project_id,w.id)=(s.project_id,s.worker_id)
	WHERE (b.credential_id,b.project_id)=(s.credential_id,s.project_id)
	  AND (b.worker_id=s.worker_id OR b.worker_id='*')
	  AND g.can_read=1 AND c.revoked=0 AND c.is_admin=0
	  AND NOT EXISTS(SELECT 1 FROM worker_retirements r
	                 WHERE (r.project_id,r.worker_id)=(s.project_id,s.worker_id)))`

func connectorEventsSchemaInstalled(ctx context.Context, tx *sql.Tx) (bool, error) {
	var current bool
	err := tx.QueryRowContext(ctx, `SELECT typeof(value)='text' AND value=? FROM metadata WHERE key=?`,
		strconv.Itoa(ConnectorEventsSchemaVersion), "schema:"+ConnectorEventsDomain).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ValidateConnectorEventsCatalog(ctx, tx, false)
	}
	if err != nil {
		return false, storageError(err)
	}
	if !current {
		return false, Fail("schema_invalid", "The connector events schema version is not current.", 500)
	}
	if err := ValidateConnectorEventsCatalog(ctx, tx, true); err != nil {
		return false, err
	}
	return true, nil
}

// RetireLostConnectorEventSubscriptions applies final worker access inside
// the caller's grant mutation transaction. An empty project means the whole
// credential, used only for whole-credential revocation.
func RetireLostConnectorEventSubscriptions(ctx context.Context, tx *sql.Tx, credential, project string) error {
	installed, err := connectorEventsSchemaInstalled(ctx, tx)
	if err != nil || !installed {
		return err
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM connector_event_subscriptions AS s
		WHERE s.credential_id=? AND (?='' OR s.project_id=?) AND NOT `+connectorEventLiveRead+
		` RETURNING project_id,worker_id`, credential, project, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	// One credential owns a bounded number of subscriptions. Duplicate worker
	// topics coalesce; these hints carry no callback or credential data.
	for rows.Next() {
		var scope Scope
		if err := rows.Scan(&scope.ProjectID, &scope.WorkerID); err != nil {
			return err
		}
		hintRetiredConnectorEventWorker(ctx, tx, scope)
	}
	return rows.Err()
}

// RetireWorkerEventSubscriptions is called only after the same writer has
// recorded irreversible retirement of the named worker.
func RetireWorkerEventSubscriptions(ctx context.Context, tx *sql.Tx, project, worker string) error {
	installed, err := connectorEventsSchemaInstalled(ctx, tx)
	if err != nil || !installed {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM connector_event_subscriptions WHERE project_id=? AND worker_id=?`, project, worker)
	if err != nil {
		return err
	}
	removed, err := result.RowsAffected()
	if err == nil && removed > 0 {
		hintRetiredConnectorEventWorker(ctx, tx, Scope{ProjectID: project, WorkerID: worker})
	}
	return err
}

func hintRetiredConnectorEventWorker(ctx context.Context, tx *sql.Tx, scope Scope) {
	if changes, ok := ctx.Value(eventChangesKey{}).(*eventChanges); ok && changes != nil && changes.tx == tx {
		changes.topics[messageNotificationTopic(scope, true, true)] = struct{}{}
	}
}
