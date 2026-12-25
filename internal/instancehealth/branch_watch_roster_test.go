package instancehealth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestUnreadableBranchRosterKeepsOnlyAffectedProjectOnHold(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	healthy := &branchFixture{head: strings.Repeat("a", 40), red: true}
	held := &branchFixture{head: strings.Repeat("b", 40), red: true}
	var deliveries []string
	var deliveryMu sync.Mutex
	pusher := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveryMu.Lock()
		deliveries = append(deliveries, r.Header.Get("Title"))
		deliveryMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer pusher.Close()
	m := instancehealth.New(f.store, instancehealth.Config{
		Now: func() time.Time { return now },
		BranchCI: func(_ context.Context, project string) instancehealth.BranchCIReader {
			if project == f.home {
				return healthy
			}
			return held
		},
		Pusher: instancehealth.NewPusher(pusher.URL, pusher.Client()),
	})
	for _, project := range []string{f.home, f.other} {
		if _, err := f.store.DB().ExecContext(ctx, `INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'fixture',?)`, project, now.Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	// Preserve both a detector-authored warning and its original tracking
	// bytes. Introduce an unreadable retained list, not a watch deletion.
	subject := f.other + " develop"
	metaKey := "instance_health:branch_ci:" + subject
	var oldID, oldState string
	if err := f.store.DB().QueryRowContext(ctx, `SELECT id FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, subject).Scan(&oldID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, metaKey).Scan(&oldState); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE project_watched_branches SET branches_json='["develop","develop"]' WHERE project_id=?`, f.other); err != nil {
		t.Fatal(err)
	}
	_, err := core.AllWatchedBranches(ctx, f.store.DB())
	var storedErr *core.Error
	if !errors.As(err, &storedErr) || storedErr.Code != "storage_unavailable" {
		t.Fatalf("strict watch reader changed its contract: %v", err)
	}
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatalf("set operator: %d", w.Code)
	}
	rejectedCtx, cancel := context.WithCancel(ctx)
	cancel()
	if got, unreadable, err := core.WatchedBranchRoster(rejectedCtx, f.store.DB()); err == nil || got != nil || unreadable != nil {
		t.Fatalf("cancelled roster must not act as a partial read: %#v %#v %v", got, unreadable, err)
	}
	heldReads := held.readHeads
	healthyReads := healthy.readHeads
	now = now.Add(25 * time.Hour)
	if err := m.Check(ctx); !errors.Is(err, instancehealth.ErrBranchPushWatchRead) {
		t.Fatalf("isolation hid unreadable watch diagnostics: %v", err)
	}
	var newID, state, lastPush, newState string
	if err := f.store.DB().QueryRowContext(ctx, `SELECT id,state,last_push_at FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=?`, subject).Scan(&newID, &state, &lastPush); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, metaKey).Scan(&newState); err != nil {
		t.Fatal(err)
	}
	if held.readHeads != heldReads || newID != oldID || state != "open" || oldState != newState || lastPush != "" {
		t.Fatalf("unreadable project was polled or not retained: reads=%d/%d id=%s/%s state=%s last_push=%q", held.readHeads, heldReads, newID, oldID, state, lastPush)
	}
	deliveryMu.Lock()
	pushes := slices.Clone(deliveries)
	deliveryMu.Unlock()
	inbox := pending(t, f.store, f.operator)
	if !slices.ContainsFunc(inbox, func(body string) bool {
		return strings.Contains(body, "branch_ci_failed:"+f.home+" develop")
	}) || slices.ContainsFunc(inbox, func(body string) bool {
		return strings.Contains(body, "branch_ci_failed:"+f.other+" develop")
	}) {
		t.Fatalf("independent project did not get its operator inbox opening: %v", inbox)
	}
	if healthy.readHeads <= healthyReads || !slices.ContainsFunc(pushes, func(title string) bool {
		return strings.Contains(title, f.home+" develop")
	}) || slices.ContainsFunc(pushes, func(title string) bool {
		return strings.Contains(title, f.other+" develop")
	}) {
		t.Fatalf("independent project did not get normal critical delivery: %v", pushes)
	}
	// A successful, explicitly empty watch remains removal authority.
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE project_watched_branches SET branches_json='[]',revision=2 WHERE project_id=?`, f.other); err != nil {
		t.Fatal(err)
	}
	if err := m.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRowContext(ctx, `SELECT state FROM instance_health_issues WHERE id=?`, oldID).Scan(&state); err != nil || state != "resolved" {
		t.Fatalf("authoritative empty selection no longer clears old episode: state=%q err=%v", state, err)
	}
}
