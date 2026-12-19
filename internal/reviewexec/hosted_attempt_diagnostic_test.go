package reviewexec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHostedAttemptDiagnosticExactRead(t *testing.T) {
	f, a, _ := evidenceFixture(t, "hosted", true)
	a, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "active", "trigger_posted", "123")
	if err != nil {
		t.Fatal(err)
	}
	read := func(project, pull, attempt, token string, status int) hostedAttemptDiagnostic {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+project+"/reviews/pulls/"+pull+"/hosted-attempt/"+attempt, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		f.serveReview(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d want %d; %s", w.Code, status, w.Body.String())
		}
		var result hostedAttemptDiagnostic
		if status == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid projection")
		}
		return result
	}
	read(attemptProject, "2", a.ID, "", 401)
	read(attemptProject, "1", a.ID, f.reader, 404)
	read(attemptProject, "2", "review_attempt_"+strings.Repeat("e", 32), f.reader, 404)
	read(otherAttemptProject, "2", a.ID, f.other, 404)
	if got := read(attemptProject, "2", a.ID, f.reader, 200); got.AttemptID != a.ID || got.HeadSHA != a.Anchor.CandidateSHA || got.PullNumber != 2 || got.State != "check_evidence_unavailable" || got.ObservedAt != "" {
		t.Fatal(got)
	}
	now := stamp()
	ev := ActivityEvidence{AttemptID: a.ID, HeadSHA: a.Anchor.CandidateSHA, Kind: "hosted_check_observed", ObservedAt: now, TriggerID: "123", CheckRunID: 1, CheckStartedAt: now}
	if err := f.e.RecordActivityEvidence(t.Context(), attemptProject, a.ID, ev); err != nil {
		t.Fatal(err)
	}
	before := evidenceState(t, f, a)
	if got := read(attemptProject, "2", a.ID, f.reader, 200); got.State != "check_observed" || got.ObservedAt != ev.ObservedAt {
		t.Fatal(got)
	}
	if after := evidenceState(t, f, a); after != before {
		t.Fatal("read changed stored attempt")
	}
	ev.CheckFinishedAt = stamp()
	if err := f.e.RecordActivityEvidence(t.Context(), attemptProject, a.ID, ev); err != nil {
		t.Fatal(err)
	}
	if got := read(attemptProject, "2", a.ID, f.reader, 200); got.State != "check_evidence_unavailable" || got.ObservedAt != "" {
		t.Fatal(got)
	}
	admissionSQL(t, f, `UPDATE credentials SET revoked=1 WHERE id='exec-reader-cred'`)
	read(attemptProject, "2", a.ID, f.reader, 401)
}
