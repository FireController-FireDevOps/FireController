package historycollect

import (
	"database/sql"
	"sync"
	"testing"
	"time"
)

func TestCollectionWorkerCanceledClaimReleasesContendedCommit(t *testing.T) {
	f, e, scope, receipt := collectionWorkerSetup(t, Selection{[]int64{47}})
	entered, releaseProvider := make(chan struct{}), make(chan struct{})
	contended, releaseRetry := make(chan struct{}), make(chan struct{})
	var providerOnce, retryOnce, observedOnce sync.Once
	unblockProvider := func() { providerOnce.Do(func() { close(releaseProvider) }) }
	unblockRetry := func() { retryOnce.Do(func() { close(releaseRetry) }) }
	f.provider.after = func(call stepCall) error {
		if call.resource == "pull" {
			close(entered)
			<-releaseProvider
		}
		return nil
	}
	e.onWriteContention = func(phase string) {
		if phase == "commit" {
			observedOnce.Do(func() {
				close(contended)
				<-releaseRetry
			})
		}
	}
	done := make(chan error, 1)
	go func() { defer close(done); _, err := e.advance(t.Context()); done <- err }()
	defer func() { unblockProvider(); unblockRetry(); collectionJoin(t, done) }()

	wait := func(ch <-chan struct{}, stage string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("worker did not reach %s", stage)
		}
	}
	writer := func() *sql.Tx {
		t.Helper()
		tx, err := f.store.DB().BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "UPDATE workers SET name=name WHERE project_id=? AND id=?", scope.ProjectID, scope.WorkerID); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		return tx
	}
	wait(entered, "provider acquisition")
	first := writer()
	defer first.Rollback()
	unblockProvider()
	wait(contended, "commit contention")
	if err := first.Rollback(); err != nil {
		t.Fatal(err)
	}
	running := collectionWorkerRead(t, e, scope, receipt.ID)
	if _, err := e.Change(t.Context(), scope, receipt.ID, "cancel-old-revision", "cancel", receipt.Revision); err == nil {
		t.Fatal("stale cancellation unexpectedly changed the claim")
	}
	if got := collectionWorkerRead(t, e, scope, receipt.ID); got.State != "running" || got.Revision != running.Revision {
		t.Fatalf("stale cancellation changed the running claim: %+v", got)
	}
	if _, err := e.Change(t.Context(), scope, receipt.ID, "cancel-contended-commit", "cancel", running.Revision); err != nil {
		t.Fatal(err)
	}
	second := writer()
	defer second.Rollback()
	unblockRetry()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("canceled acquisition returned an error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled acquisition still occupies its slot while the writer is held")
	}
	if err := second.Rollback(); err != nil {
		t.Fatal(err)
	}
	canceled := collectionWorkerRead(t, e, scope, receipt.ID)
	if canceled.State != "canceled" || canceled.Revision != running.Revision+1 || canceled.PageCount != 0 {
		t.Fatalf("canceled claim changed or wrote its in-flight page: %+v", canceled)
	}
}

func TestCollectionWorkerRegistryKeepsReplacementAndExactScope(t *testing.T) {
	e := new(Engine)
	id := stepIdentity{project: "project_one", id: "collection_one", revision: 2}
	oldCanceled, currentCanceled := false, false
	old := e.registerActiveStep(id, func() { oldCanceled = true })
	current := e.registerActiveStep(id, func() { currentCanceled = true })
	e.clearActiveStep(old)
	e.cancelActiveStep(stepIdentity{project: "project_two", id: id.id, revision: id.revision})
	e.cancelActiveStep(stepIdentity{project: id.project, id: id.id, revision: 1})
	if oldCanceled || currentCanceled {
		t.Fatal("cancel matched the wrong registration")
	}
	e.cancelActiveStep(id)
	if oldCanceled || !currentCanceled {
		t.Fatal("exact cancel did not reach the replacement registration")
	}
	e.clearActiveStep(current)
	if len(e.activeSteps) != 0 {
		t.Fatal("finished registration not removed")
	}
}
