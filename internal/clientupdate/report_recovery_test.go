//go:build !windows

package clientupdate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestHealthReportResolvesRetainedReferenceAfterHostnameChange(t *testing.T) {
	f := setup(t)
	bound, profileErr := profile.LoadBinding(f.binding.ProfilesFile, f.binding.Profile)
	if profileErr != nil {
		t.Fatal(profileErr)
	}
	service, err := client.New(t.Context(), bound)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	// Construct an actual report using a previous host's machine reference.
	// Do not change the real machine's hostname for this test.
	reference := "machine_" + strings.Repeat("7", 32)
	identity, err := service.HealthReportIdentity(t.Context(), "", "controller_fault", reference)
	if err != nil || identity == "" {
		t.Fatal(identity, err)
	}
	receipt, err := service.ReportHealthIssueForIdentity(t.Context(), "old-host-open", "", "controller_fault", "open", "prior host failure", reference, identity)
	if err != nil || receipt.Identity != identity {
		t.Fatal(receipt, err)
	}
	context := service.Identity()
	state := f.readState()
	state.Failure = &Failure{Reported: true, ReportTarget: &reportTarget{
		Binding: f.binding, InstanceID: context.InstanceID, WorkerID: context.WorkerID,
		Identity: receipt.Identity, Reference: reference,
	}}
	if err := f.writeState(state); err != nil {
		t.Fatal(err)
	}
	f.report(t.Context(), service, f.binding)
	if f.issues("open") != 0 || f.issues("resolved") != 1 || f.readState().Failure != nil {
		t.Fatal("resolution did not use retained machine reference")
	}
}

func TestHealthReportLostResolutionReplyDoesNotSuppressNewHelperFailure(t *testing.T) {
	f := setup(t)
	target := f.openUpdateFailure(t)
	if target.Reference == "" {
		t.Fatal("the report did not retain its original reference")
	}
	ready := f.handler.Load()
	var writes atomic.Int32
	keys := make(chan string, 8)
	f.service.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/health-issues/controller_fault") {
			keys <- r.Header.Get("Idempotency-Key")
			if writes.Add(1) == 1 {
				// Commit the original resolution at the service, but replace
				// its success reply with an unavailable response.
				recorder := httptest.NewRecorder()
				ready.ServeHTTP(recorder, r)
				if recorder.Code != http.StatusOK {
					t.Errorf("resolution was not actually committed: %d", recorder.Code)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		ready.ServeHTTP(w, r)
	})
	f.publish(newRelease(revisionC))
	// publish swaps the mux. The handler above must route to the fresh offer.
	ready = f.handler.Load()
	if result, err := f.checkNow(); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	pending := f.readState().Failure
	if pending == nil || pending.Attempts != 0 || !pending.Reported || pending.ReportTarget == nil ||
		pending.ReportTarget.ResolutionKey == "" || f.issues("open") != 0 || f.issues("resolved") != 1 {
		t.Fatal("lost acknowledgement did not retain the exact resolution", pending)
	}
	firstKey := <-keys
	if firstKey != pending.ReportTarget.ResolutionKey {
		t.Fatal("sent resolution key is not durable")
	}
	for start := 1; start <= helperStarts+1; start++ {
		restored, err := startFixtureHelper(t.Context(), f.Installation, revisionC)
		if err != nil || restored != (start > helperStarts) {
			t.Fatal(start, restored, err)
		}
	}
	failed := f.readState().Failure
	if failed == nil || failed.Attempts != maxAttempts || failed.Revision != revisionC ||
		failed.ReportTarget == nil || failed.ReportTarget.ResolutionKey != firstKey {
		t.Fatal("new helper failure lost the pending resolution", failed)
	}
	if _, err := f.checkNow(); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 3 {
		t.Fatal("expected exact resolution replay followed by new open report", writes.Load())
	}
	if replay, open := <-keys, <-keys; replay != firstKey || open == firstKey {
		t.Fatal("incorrect resolution replay/new failure keys", replay, open)
	}
	latest := f.readState().Failure
	if latest == nil || !latest.Reported || latest.Revision != revisionC || latest.Attempts != maxAttempts ||
		latest.ReportTarget == nil || latest.ReportTarget.ResolutionKey != "" ||
		f.issues("open") != 1 || f.issues("resolved") != 1 {
		t.Fatal("new helper failure disappeared after resolving previous report", latest)
	}
}
