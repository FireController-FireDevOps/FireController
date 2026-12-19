package reviewexec

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// putSetting writes one operator setting through the real settings route.
func putSetting(t *testing.T, f *attemptFixture, key, scope, value string, revision int) {
	t.Helper()
	mux := http.NewServeMux()
	opvars.Register(mux, f.store)
	body := fmt.Sprintf(`{"scope":%q,"value":%q,"expected_revision":%d}`, scope, value, revision)
	request := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+attemptProject+"/settings/"+key, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+f.admin)
	request.Header.Set("Idempotency-Key", "set-"+key+"-"+value)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, request)
	if w.Code != 200 {
		t.Fatal(key, w.Code, w.Body)
	}
}

func TestSummaryPostsHoldKeepsSummaryQueuedUntilReleased(t *testing.T) {
	f, _, id := checkpointFixture(t, 0)
	putSetting(t, f, settingsmodel.SummaryPosts, "project", "hold", 0)
	r, _ := checkpointRequest(t, f, id, "held-summary")
	p := &checkpointFake{}
	cancel, done := checkpointStart(t, f.e, p)
	time.Sleep(1500 * time.Millisecond)
	if posts, _ := p.counts(); posts != 0 {
		t.Fatal("held project posted", posts)
	}
	if v := checkpointRead(t, f, r.ID); v.State != "queued" {
		t.Fatal("held summary left the queue", v)
	}
	putSetting(t, f, settingsmodel.SummaryPosts, "project", "on", 1)
	v := checkpointTerminal(t, f, r.ID)
	checkpointStop(t, cancel, done)
	if v.State != "published" {
		t.Fatal(v)
	}
}

type repairReader struct{ writes int }

func (r *repairReader) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	return reviewprovider.Repository{}, nil
}
func (r *repairReader) Pull(context.Context, string, int64) (reviewprovider.Pull, error) {
	return reviewprovider.Pull{}, nil
}
func (r *repairReader) ContainsCommit(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (r *repairReader) ResyncPullBase(_ context.Context, _ string, number int64, baseRef, head, parentHead string) (reviewprovider.Pull, bool, error) {
	r.writes++
	return reviewprovider.Pull{Number: number, BaseRef: baseRef, HeadSHA: head, BaseSHA: parentHead}, true, nil
}

func TestBaseRepairHoldStopsTheGitHubWrite(t *testing.T) {
	f := newAttemptFixture(t)
	child := reviewprovider.Pull{Number: 9, RepositoryID: 701, State: "open", HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "branch-1", ChangedFiles: 1}
	parent := reviewprovider.Pull{Number: 1, HeadSHA: strings.Repeat("c", 40)}
	reader := &repairReader{}
	if _, ok, _ := resyncStalePullBase(f.e.WithBaseRepair(t.Context(), attemptProject), reader, "o/r", child, parent); reader.writes != 1 {
		t.Fatal("default must repair", ok, reader.writes)
	}
	putSetting(t, f, settingsmodel.BaseRepair, "project", "hold", 0)
	if _, ok, _ := resyncStalePullBase(f.e.WithBaseRepair(t.Context(), attemptProject), reader, "o/r", child, parent); ok || reader.writes != 1 {
		t.Fatal("held repair wrote", ok, reader.writes)
	}
}

func TestCLISlotsSettingLimitsInstanceAdmission(t *testing.T) {
	f := newAttemptFixture(t)
	tx, err := f.store.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	full, err := cliInstanceFull(t.Context(), tx)
	tx.Rollback()
	if err != nil || full {
		t.Fatal("empty instance is full", full, err)
	}
	putSetting(t, f, settingsmodel.CLISlots, "instance", "1", 0)
	f.configure(t, attemptProject, "test-capability", 0, false)
	operation := f.enqueue(t, attemptProject, "slot-holder", "cli", 2, 1)
	f.start(t, attemptProject, operation)
	if tx, err = f.store.DB().BeginTx(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if full, err = cliInstanceFull(t.Context(), tx); err != nil || !full {
		t.Fatal("one running CLI review must fill a one-slot instance", full, err)
	}
}

func TestPollIntervalsFollowExplicitSettingsWithWebhookFloor(t *testing.T) {
	for name, c := range map[string]struct {
		webhooks         bool
		open, ci         time.Duration
		wantOpen, wantCI time.Duration
	}{
		"defaults kept":           {false, 0, 0, time.Minute, 5 * time.Minute},
		"setting replaces":        {false, 20 * time.Second, 30 * time.Second, 20 * time.Second, 30 * time.Second},
		"webhook fallback floors": {true, 20 * time.Second, 30 * time.Second, webhookFallbackOpenInterval, webhookFallbackCIInterval},
		"slower than fallback":    {true, time.Hour, time.Hour, time.Hour, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			s := newLifecycleSchedule(LifecycleSyncOptions{Now: time.Now, OpenInterval: time.Minute, CIInterval: 5 * time.Minute, WebhookHints: c.webhooks})
			calls := 0
			s.pollSettings = func(string) (time.Duration, time.Duration) { calls++; return c.open, c.ci }
			now := time.Now()
			open, ci := s.pollIntervals("project", now)
			s.pollIntervals("project", now.Add(30*time.Second))
			if open != c.wantOpen || ci != c.wantCI || calls != 1 {
				t.Fatal(open, ci, calls)
			}
		})
	}
}
