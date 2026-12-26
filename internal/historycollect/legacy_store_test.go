package historycollect

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type Receipt struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	State    string `json:"state"`
}

type Engine struct {
	store             *core.Store
	provider          Provider
	fingerprint       string
	start             sync.Mutex
	running           bool
	stepMu            sync.Mutex
	activeSteps       map[stepIdentity]context.CancelFunc
	wake              chan struct{}
	captureHTTPActive chan struct{}
	waitMu            sync.Mutex
	waiters           map[string]map[*waiter]struct{}
	waitCount         int
	principals        map[string]int
	waitLifetime      context.Context
	// Optional in-process observation of a refused worker write attempt.
	onWriteContention func(string)
}

// EngineOption composes trusted application integrations before use.
type EngineOption func(*Engine)

// WithWaitLifetime detaches result observers when the service stops. It never
// cancels accepted collection work or provider acquisition.
func WithWaitLifetime(ctx context.Context) EngineOption {
	return func(e *Engine) { e.waitLifetime = ctx }
}

func New(store *core.Store, provider Provider, fingerprint string, options ...EngineOption) (*Engine, error) {
	if store == nil || provider != nil && !digestPattern.MatchString(fingerprint) || provider == nil && fingerprint != "" {
		return nil, core.Fail("configuration_invalid", "The history reader configuration is invalid.", 500)
	}
	e := &Engine{store: store, provider: provider, fingerprint: fingerprint, wake: make(chan struct{}, 1), captureHTTPActive: make(chan struct{}, maxConcurrentCaptureResponses), waiters: make(map[string]map[*waiter]struct{}), principals: make(map[string]int)}
	for _, option := range options {
		if option == nil {
			return nil, core.Fail("configuration_invalid", "The history reader configuration is invalid.", 500)
		}
		option(e)
	}
	return e, nil
}

func stamp() string { return core.ReceiptTimestamp(time.Now()) }
func conflict() error {
	return core.Fail("revision_conflict", "The collection changed; read its current state.", 409)
}

// Foreground calls use authenticated Store transactions in addition to binding
// collection work to an explicit active worker in the selected project.
func checkBoundWorker(ctx context.Context, tx *sql.Tx, scope core.Scope) error {
	if scope.ProjectID == "" || scope.WorkerID == "" {
		return core.Fail("worker_required", "Select the collection project and worker.", 400)
	}
	return core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID)
}

func checkCapacity(ctx context.Context, tx *sql.Tx, projectID string) error {
	var total, project int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),COALESCE(sum(CASE WHEN project_id=? THEN 1 ELSE 0 END),0) FROM history_collections WHERE state IN ('queued','running')`, projectID).Scan(&total, &project); err != nil {
		return err
	}
	if total >= maxPendingCollections || project >= maxPendingPerProject {
		return core.Fail("overloaded", "History collection capacity is occupied; try later.", 429)
	}
	return nil
}

// Enqueue performs only local storage work. Result waiting and provider work are
// separate; exact original-key replay remains useful with a disabled reader.
func (e *Engine) Enqueue(ctx context.Context, scope core.Scope, key string, selection Selection) (json.RawMessage, error) {
	s, err := Normalize(selection)
	if err != nil {
		return nil, err
	}
	mutation := core.Mutation{Operation: "history.collect", Target: "collections", Key: key, Request: s,
		Authorize: func(ctx context.Context, tx *sql.Tx) error { return checkBoundWorker(ctx, tx, scope) }}
	result, err := e.store.Mutate(ctx, scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if e.provider == nil {
			return nil, core.Fail("collection_unavailable", "No history reader is configured.", 409)
		}
		if err := checkCapacity(ctx, tx, scope.ProjectID); err != nil {
			return nil, err
		}
		var repositoryID int64
		if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&repositoryID); err != nil {
			return nil, err
		}
		if repositoryID <= 0 {
			return nil, storageError()
		}
		if !validRepositoryID(repositoryID) {
			return nil, invalid()
		}
		id, at := core.NewID("history_collection"), stamp()
		body, _ := json.Marshal(s)
		position, _ := json.Marshal(Start())
		if _, err := tx.ExecContext(ctx, `INSERT INTO history_collections(id,project_id,repository_id,actor_id,worker_id,reader_fingerprint,selection_json,state,revision,reason,position_json,pass_number,page_count,record_count,created_at,updated_at) VALUES(?,?,?,?,?,?,?,'queued',1,'',?,1,0,0,?,?)`, id, scope.ProjectID, repositoryID, scope.PrincipalID, scope.WorkerID, e.fingerprint, string(body), string(position), at, at); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "history.collection_created", id, 1, struct{}{}); err != nil {
			return nil, err
		}
		return Receipt{ID: id, Revision: 1, State: "queued"}, nil
	})
	if err == nil {
		e.signal()
	}
	return result, err
}

func (e *Engine) Read(ctx context.Context, scope core.Scope, id string) (Operation, error) {
	var result Operation
	if !operationPattern.MatchString(id) {
		return result, invalid()
	}
	err := e.store.ReadRetainedProject(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		if err := checkBoundWorker(ctx, tx, scope); err != nil {
			return err
		}
		r, err := readOperation(ctx, tx, scope.ProjectID, id)
		result = r.Operation
		return err
	})
	return result, err
}

// Change is a guarded explicit local action. Resume starts a new retained pass
// at page one of the unfinished resource; cancellation never erases captures.
func (e *Engine) Change(ctx context.Context, scope core.Scope, id, key, action string, expected int64) (json.RawMessage, error) {
	if !operationPattern.MatchString(id) || expected < 1 || action != "resume" && action != "cancel" {
		return nil, invalid()
	}
	request := struct {
		ExpectedRevision int64  `json:"expected_revision"`
		Action           string `json:"action"`
	}{expected, action}
	mutation := core.Mutation{Operation: "history." + action, Target: id, Key: key, Request: request,
		Authorize: func(ctx context.Context, tx *sql.Tx) error { return checkBoundWorker(ctx, tx, scope) }}
	result, err := e.store.Mutate(ctx, scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		r, err := readOperation(ctx, tx, scope.ProjectID, id)
		if err != nil {
			return nil, err
		}
		if r.Revision != expected {
			return nil, &core.Error{Code: "revision_conflict", Message: "The collection changed; read its current state.", Status: 409, Details: map[string]int64{"current_revision": r.Revision}}
		}
		if r.State == "completed" || r.State == "canceled" || action == "resume" && r.State != "paused" {
			return nil, conflict()
		}
		state, pass, fingerprint := "canceled", r.PassNumber, r.fingerprint
		if action == "resume" {
			if scope.PrincipalID != r.actor || scope.WorkerID != r.worker {
				return nil, core.Fail("collection_binding_changed", "Resume using the initiating principal and worker, or start a new selected collection.", 409)
			}
			if e.provider == nil {
				return nil, core.Fail("collection_unavailable", "No history reader is configured.", 409)
			}
			if err := checkCapacity(ctx, tx, scope.ProjectID); err != nil {
				return nil, err
			}
			state, pass, fingerprint = "queued", pass+1, e.fingerprint
			r.Position.Page = 1
		}
		if !collectionRevisionHasHeadroom(r.Revision, state) {
			return nil, storageError()
		}
		position, _ := json.Marshal(r.Position)
		if _, err := tx.ExecContext(ctx, `UPDATE history_collections SET state=?,revision=revision+1,reason='',position_json=?,pass_number=?,reader_fingerprint=?,updated_at=? WHERE project_id=? AND id=? AND revision=?`, state, string(position), pass, fingerprint, stamp(), scope.ProjectID, id, expected); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "history.collection_changed", id, expected+1, struct{}{}); err != nil {
			return nil, err
		}
		return Receipt{ID: id, Revision: expected + 1, State: state}, nil
	})
	if err == nil {
		if action == "cancel" {
			e.cancelActiveStep(stepIdentity{scope.ProjectID, id, expected})
		}
		e.notify(id)
		e.signal()
	}
	return result, err
}
