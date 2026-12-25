package inbox_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestControllerNoticeRolesRequireReplayableNewHolder(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	// Existing stores can retain exact opaque worker IDs. The ordinary role
	// ledger permits up to 256 bytes; Controller event replay permits 128.
	valid := strings.Repeat("w", 128)
	tooLong := valid + "x"
	unsafe := "retained%worker"
	for i, worker := range []string{valid, tooLong, unsafe} {
		if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.a, worker, "Retained "+string(rune('A'+i))); err != nil {
			t.Fatal(err)
		}
	}
	set := func(role, worker, key string, revision int) map[string]any {
		t.Helper()
		var out map[string]any
		decode(t, f.request(http.MethodPut, f.path(f.a, "roles/"+role), f.clientA, f.sender, key, map[string]any{"expected_revision": revision, "worker_id": worker}), http.StatusOK, &out)
		return out
	}
	for _, role := range []string{"contact", "review-queue-owner"} {
		for i, worker := range []string{tooLong, unsafe} {
			key := role + "-invalid-" + string(rune('A'+i))
			errorCode(t, f.request(http.MethodPut, f.path(f.a, "roles/"+role), f.clientA, f.sender, key, map[string]any{"expected_revision": 0, "worker_id": worker}), http.StatusBadRequest, "validation_failed")
		}
		var rows int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM project_roles WHERE project_id=? AND role=?", f.a, role).Scan(&rows); err != nil || rows != 0 {
			t.Fatal("rejected role was retained", rows, err)
		}
		if got := set(role, valid, role+"-valid", 0); got["worker_id"] != valid {
			t.Fatal("changed exact valid identity", got)
		}
	}
	if got := set("ordinary-role", tooLong, "ordinary-long-holder", 0); got["worker_id"] != tooLong {
		t.Fatal("restricted an unrelated role", got)
	}
	// A real notice is published to the selected owner in the presence of a
	// different eligible follower. Replaying after an explicit vacancy keeps
	// the original recipient rather than re-resolving or silently redirecting.
	scope := core.Scope{ProjectID: f.a, PrincipalID: "test-review-owner"}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: f.a, WorkerID: f.recipient}, 1)
	}); err != nil {
		t.Fatal(err)
	}
	publish := func() {
		t.Helper()
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			return reviews.PublishFollowerNotice(ctx, tx, scope, 1, "immutable-notice-key", "review ready")
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	set("review-queue-owner", "", "vacate-owner", 1)
	publish()
	var count int
	var recipient string
	if err := f.store.DB().QueryRow("SELECT count(*), max(recipient_worker_id) FROM inbox_messages WHERE project_id=?", f.a).Scan(&count, &recipient); err != nil || count != 1 || recipient != valid {
		t.Fatal("lost original receipt or recipient", count, recipient, err)
	}
}

// Model a prior role write and preserved receipt using the actual mutation
// owner. The new admission check must not reinterpret or erase history.
func TestControllerNoticeRoleRetainedIncompatibleHolderCanBeVacated(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	worker := strings.Repeat("x", 129)
	if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.a, worker, "Retained notice holder"); err != nil {
		t.Fatal(err)
	}
	const role = "review-queue-owner"
	path := f.path(f.a, "roles/"+role)
	r := httptest.NewRequest(http.MethodPut, path, nil)
	r.SetPathValue("project_id", f.a)
	r.Header.Set("Authorization", "Bearer "+f.clientA)
	r.Header.Set("X-FC-Worker", f.sender)
	scope, err := f.store.Scope(r, "write")
	if err != nil {
		t.Fatal(err)
	}
	original := struct {
		ExpectedRevision int64  `json:"expected_revision"`
		WorkerID         string `json:"worker_id"`
	}{0, worker}
	const key = "old-holder-receipt"
	const at = "2026-01-01T00:00:00Z"
	old, err := f.store.Mutate(t.Context(), scope, core.Mutation{Operation: "projects.role", Target: role, Key: key, Request: original}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO project_roles VALUES(?,?,?,1,?,?)", f.a, role, worker, scope.PrincipalID, at); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO project_role_history(project_id,role,revision,worker_id,actor_id,actor_worker_id,created_at) VALUES(?,?,1,?,?,?,?)", f.a, role, worker, scope.PrincipalID, scope.WorkerID, at); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "project.role_changed", role, 1, map[string]string{"role": role}); err != nil {
			return nil, err
		}
		return inbox.Role{Role: role, WorkerID: worker, State: "held", Revision: 1, UpdatedAt: at}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Items []inbox.Role `json:"items"`
	}
	decode(t, f.request(http.MethodGet, f.path(f.a, "roles"), f.clientA, f.sender, "", nil), http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].WorkerID != worker {
		t.Fatal("historical holder hidden", list)
	}
	replay := func() {
		t.Helper()
		response := f.request(http.MethodPut, path, f.clientA, f.sender, key, original)
		decode(t, response, http.StatusOK, nil)
		if strings.TrimSpace(response.Body.String()) != string(old) {
			t.Fatal("original receipt changed", response.Body.String())
		}
	}
	replay()
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: f.a, WorkerID: f.recipient}, 1)
	}); err != nil {
		t.Fatal(err)
	}
	publish := func() error {
		return f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			return reviews.PublishFollowerNotice(ctx, tx, scope, 1, "retained-holder-notice", "review ready")
		})
	}
	var failure *core.Error
	if err := publish(); !errors.As(err, &failure) || failure.Code != "validation_failed" {
		t.Fatal("historical incompatible owner did not refuse notification", err)
	}
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM inbox_messages WHERE project_id=?", f.a).Scan(&count); err != nil || count != 0 {
		t.Fatal("notice silently redirected", count, err)
	}
	decode(t, f.request(http.MethodPut, path, f.clientA, f.sender, "vacate-old", map[string]any{"expected_revision": 1, "worker_id": ""}), http.StatusOK, nil)
	replay()
	if err := publish(); err != nil {
		t.Fatal("explicit vacancy did not restore follower notification", err)
	}
	var recipient string
	if err := f.store.DB().QueryRow("SELECT recipient_worker_id FROM inbox_messages WHERE project_id=?", f.a).Scan(&recipient); err != nil || recipient != f.recipient {
		t.Fatal("incorrect explicit vacancy recipient", recipient, err)
	}
}
