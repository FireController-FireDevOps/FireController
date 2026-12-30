package core

import "context"

// MaxConnectorWorkers bounds the workers one connector may act as in one
// project. A connector with several workers in a project names its acting
// worker on every call; see docs/remote-mcp.md#several-workers.
const MaxConnectorWorkers = 16

// Bound discovery responses only. A wildcard still covers every active worker.
const maxDiscoveredWorkers = MaxConnectorProjects * 200

// connectorMayActAs reports whether the credential may act as the worker in
// the project.
func connectorMayActAs(ctx context.Context, q querier, credential, project, worker string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM connector_credentials WHERE credential_id=? AND project_id=? AND worker_id IN (?,'*'))
		AND EXISTS(SELECT 1 FROM workers WHERE project_id=? AND id=?)`, credential, project, worker, project, worker).Scan(&ok)
	if err != nil {
		return false, storageError(err)
	}
	return ok, nil
}

// RequireConnectorWorker refuses a connector acting for a worker outside its
// own binding, such as reporting another worker's health issue. Other
// credentials are unaffected; the handler keeps its own project checks.
func RequireConnectorWorker(ctx context.Context, q querier, scope Scope, worker string) error {
	if !scope.connector || worker == scope.WorkerID {
		return nil
	}
	credential, err := currentCredential(ctx, q, scope.tokenHash)
	if err != nil {
		return err
	}
	ok, err := connectorMayActAs(ctx, q, credential.id, scope.ProjectID, worker)
	if err != nil {
		return err
	}
	if !ok {
		return Fail("forbidden", "The credential does not grant this worker operation.", 403)
	}
	return checkWorkerNotRetired(ctx, q, scope.ProjectID, worker)
}
