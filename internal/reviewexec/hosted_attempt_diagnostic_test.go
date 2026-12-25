package reviewexec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestHostedAttemptDiagnosticReadBindingAndAuthority(t *testing.T) {
	f, a, _ := evidenceFixture(t, "hosted", true)
	a, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "active", "trigger_posted", "123")
	if err != nil {
		t.Fatal(err)
	}
	before := evidenceState(t, f, a)
	mux := http.NewServeMux()
	f.e.Register(mux)
	op := roundOperation(t, f, a.OperationID)
	check := f.e.BeginHostedObserver("test-capability", op.ProjectID, op.ID, a.ID)
	f.e.RecordHostedObserverCheckActivity(check, reviewprovider.HostedActivity{SourceID: 1, State: "active", ObservedAt: time.Now().UTC()})
	for _, tc := range []struct {
		name, path, token string
		status            int
	}{
		{"exact", "2/hosted-attempt/" + a.ID, f.reader, 200},
		{"wrong pull", "1/hosted-attempt/" + a.ID, f.reader, 404},
		{"wrong attempt", "2/hosted-attempt/review_attempt_" + strings.Repeat("e", 32), f.reader, 404},
		{"anonymous", "2/hosted-attempt/" + a.ID, "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/api/v1/projects/"+attemptProject+"/reviews/pulls/"+tc.path, nil)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatal(w.Code, w.Body.String())
			}
			if tc.status == 200 {
				var got hostedAttemptDiagnostic
				if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.AttemptID != a.ID || got.PullNumber != 2 || got.HeadSHA != op.HeadSHA || got.State != "check_observed" || got.CheckState != "active_when_observed" || got.CheckObservedAt == "" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal(w.Body.String())
				}
			}
		})
	}
	if before != evidenceState(t, f, a) {
		t.Fatal("browser diagnostic changed the retained execution")
	}
}

func TestHostedAttemptDiagnosticDoesNotTreatLocalCancellationAsProviderStop(t *testing.T) {
	observer := &HostedObserverStatus{OriginalCheckState: "active_when_observed", OriginalCheckObservedAt: "2026-12-14T09:00:00Z"}
	for _, tc := range []struct{ state, reason, want string }{
		{"cancelled", "restore_reconciled", "abandoned_locally"},
		{"cancelled", "operator_abandoned_pending", "abandoned_locally"},
		{"cancelled", "operator_verified_external_stop", "closed_by_administrator"},
		{"cancelled", "other", "not_observed"},
		{"uncertain", "hosted_finished_inventory_unproven", "result_unavailable"},
	} {
		got := projectHostedAttemptDiagnostic(Operation{State: tc.state, Reason: tc.reason}, observer)
		if got.State != tc.want || got.CheckState != "" || got.CheckObservedAt != "" {
			t.Fatalf("%+v -> %+v", tc, got)
		}
	}
}

func TestHostedAttemptDiagnosticRetainsDetachedCooldown(t *testing.T) {
	f, original, in, now := queuedCooldown(t)
	read := func(a Attempt) hostedAttemptDiagnostic {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/pulls/2/hosted-attempt/"+a.ID, nil)
		r.Header.Set("Authorization", "Bearer "+f.reader)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		var got hostedAttemptDiagnostic
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
			got.AttemptID != a.ID || got.PullNumber != 2 || got.HeadSHA != in.Anchor.CandidateSHA ||
			w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code, w.Body.String())
		}
		return got
	}
	waiting := read(original)
	if waiting.State != "not_observed" || waiting.CheckState != "" || waiting.CheckObservedAt != "" {
		t.Fatal(waiting)
	}
	*now = in.Observation.RetryNotBefore.Add(time.Second)
	next := f.start(t, attemptProject, Receipt{ID: original.OperationID})
	if next.ID == original.ID || roundOperation(t, f, original.OperationID).AttemptID != next.ID {
		t.Fatal(next)
	}
	if got := read(original); got != waiting {
		t.Fatal("replacement changed old diagnostic", got)
	}
	if got := read(next); got.State != "not_observed" {
		t.Fatal("replacement is a separate preparation", got)
	}
}

func TestHostedAttemptDiagnosticRetainsDetachedUnqueriedRetry(t *testing.T) {
	f, original, in, now := queuedCooldown(t)
	*now = in.Observation.RetryNotBefore
	retry := f.start(t, attemptProject, Receipt{ID: original.OperationID})
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := func(path string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/pulls/"+path+"/hosted-attempt/"+retry.ID, nil)
		r.Header.Set("Authorization", "Bearer "+f.reader)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code, w.Body.String())
		}
		if status == http.StatusOK {
			var got hostedAttemptDiagnostic
			want := hostedAttemptDiagnostic{AttemptID: retry.ID, PullNumber: 2, HeadSHA: in.Anchor.CandidateSHA, State: "not_observed"}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got != want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Body.String())
			}
		}
	}
	check("2", http.StatusOK)
	check("1", http.StatusNotFound)
	replacement := f.start(t, attemptProject, Receipt{ID: original.OperationID})
	if replacement.ID == retry.ID {
		t.Fatal("replacement reused interrupted attempt")
	}
	check("2", http.StatusOK)
}

func TestHostedAttemptDiagnosticRetainsDetachedSourceRetry(t *testing.T) {
	f, original, in, now := queuedCooldown(t)
	*now = in.Observation.RetryNotBefore.Add(time.Second)
	f.e.attemptNow = func() time.Time { return *now }
	f.e.sourceReadGroups = map[string]string{"test-capability": strings.Repeat("a", 64)}
	attempt := f.start(t, attemptProject, Receipt{ID: original.OperationID})
	scheduled, err := f.e.ScheduleSourceRetry(t.Context(), attemptProject, attempt.ID, attempt.Revision, sourceFailure(*now))
	if err != nil || !scheduled {
		t.Fatal(scheduled, err)
	}
	read := func(project, pull, token string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+project+"/reviews/pulls/"+pull+"/hosted-attempt/"+attempt.ID, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code, w.Body.String())
		}
		if status == http.StatusOK {
			var got hostedAttemptDiagnostic
			want := hostedAttemptDiagnostic{AttemptID: attempt.ID, PullNumber: 2, HeadSHA: in.Anchor.CandidateSHA, State: "not_observed"}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got != want {
				t.Fatal(w.Body.String())
			}
		}
	}
	read(attemptProject, "2", f.reader, http.StatusOK)
	read(attemptProject, "1", f.reader, http.StatusNotFound)
	read(attemptProject, "2", "", http.StatusUnauthorized)
	read(otherAttemptProject, "2", f.other, http.StatusNotFound)
	o := roundOperation(t, f, original.OperationID)
	*now = mustWaitTime(o.Wait.SourceRetry.RetryNotBefore).Add(time.Second)
	next := f.start(t, attemptProject, Receipt{ID: o.ID})
	if next.ID == attempt.ID || next.OperationID != o.ID {
		t.Fatal(next)
	}
	read(attemptProject, "2", f.reader, http.StatusOK)
}

func TestHostedAttemptDiagnosticRetainsDetachedPausedPreparation(t *testing.T) {
	checkHostedAttemptDiagnosticDetachedPreparation(t, "pull_scheduling_paused", true)
}

func TestHostedAttemptDiagnosticRetainsDetachedAuthorizationHold(t *testing.T) {
	checkHostedAttemptDiagnosticDetachedPreparation(t, "automation_authorization_changed", false)
}

func checkHostedAttemptDiagnosticDetachedPreparation(t *testing.T, reason string, checkScope bool) {
	t.Helper()
	f := supervisorFixture(t)
	receipt := f.enqueue(t, attemptProject, "hosted-diagnostic-paused", "hosted", 2, 1)
	attempt := f.start(t, attemptProject, receipt)
	op := roundOperation(t, f, attempt.OperationID)
	if _, err := f.e.Advance(t.Context(), attemptProject, attempt.ID, attempt.Revision, "held", reason, ""); err != nil {
		t.Fatal(err)
	}
	read := func(pull, token string, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/pulls/"+pull+"/hosted-attempt/"+attempt.ID, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatal(w.Code, w.Body.String())
		}
		if status == http.StatusOK {
			var got hostedAttemptDiagnostic
			want := hostedAttemptDiagnostic{AttemptID: attempt.ID, PullNumber: 2, HeadSHA: op.HeadSHA, State: "not_observed"}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got != want {
				t.Fatal(w.Body.String())
			}
		}
	}
	read("2", f.reader, http.StatusOK)
	if checkScope {
		read("1", f.reader, http.StatusNotFound)
		read("2", "", http.StatusUnauthorized)
	}
	replacement := f.start(t, attemptProject, receipt)
	if replacement.ID == attempt.ID {
		t.Fatal("interrupted attempt reused")
	}
	read("2", f.reader, http.StatusOK)
}
