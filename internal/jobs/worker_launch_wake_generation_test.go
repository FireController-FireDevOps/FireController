package jobs_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestFreshLaunchWakeGenerationReceiptCompatibilityAndReplay(t *testing.T) {
	for _, firstOptIn := range []bool{false, true} {
		name := "legacy-first"
		if firstOptIn {
			name = "current-first"
		}
		t.Run(name, func(t *testing.T) { checkWakeGenerationReceipt(t, firstOptIn) })
	}
}

func checkWakeGenerationReceipt(t *testing.T, firstOptIn bool) {
	a, project, writer, _, dispatcher, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	req := workerspawn.Request{WorkerType: "temporary", Name: "Fresh worker", RoleBrief: "Follow assigned brief.", Title: "Bound task", Brief: "Private",
		Host: "devhost", Kind: "codex", Model: "fixture-model", Effort: "high"}
	var spawned workerspawn.Receipt
	decodeResponse(t, a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, "generation-spawn", req), &spawned)
	path := base + "/wake/launches/" + spawned.LaunchID
	var claim workerspawn.Claim
	decodeResponse(t, a.call("POST", path+"/claim-verified", a.admin, "native-claim", map[string]string{"host": "devhost"}), &claim)
	if claim.Assignment == nil {
		t.Fatal("expected verified claim")
	}
	register := workerspawn.WakeRegistration{Host: "devhost", Claim: "native-claim", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000107", ExpectedJobRevision: claim.Assignment.Revision}
	call := func(optIn bool) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(register)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, path+"/register-wake", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+a.admin)
		request.Header.Set("Idempotency-Key", "one-binding")
		request.Header.Set("Content-Type", "application/json")
		if optIn {
			request.Header.Set(workerspawn.WakeClaimGenerationHeader, "1")
		}
		response := httptest.NewRecorder()
		a.mux.ServeHTTP(response, request)
		progressOK(t, response, 200)
		return response
	}
	var old, current *httptest.ResponseRecorder
	if firstOptIn {
		current, old = call(true), call(false)
	} else {
		old, current = call(false), call(true)
	}
	// Exact old strict response shape must remain compatible, including when
	// the original mutation was stored with the new immutable generation.
	var legacy struct {
		WorkerID  string `json:"worker_id"`
		Revision  int64  `json:"revision"`
		Kind      string `json:"kind,omitempty"`
		Host      string `json:"host,omitempty"`
		Target    string `json:"target,omitempty"`
		ClaimedAt string `json:"claimed_at,omitempty"`
		HostWake  bool   `json:"host_wake,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(old.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&legacy); err != nil || !legacy.HostWake || legacy.WorkerID != spawned.WorkerID {
		t.Fatal("old strict client cannot decode registration receipt", err)
	}
	var loc client.WakeLaunchReceipt
	decodeResponse(t, current, &loc)
	var generation int64
	if err := a.store.DB().QueryRow("SELECT generation FROM worker_host_wake_claims WHERE project_id=? AND worker_id=?", project, spawned.WorkerID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation <= 0 || loc.ClaimGeneration != generation || loc.Target != register.ChatID {
		t.Fatal("new client did not receive the exact bound positive generation")
	}
	if again := call(true); again.Body.String() != current.Body.String() {
		t.Fatal("new receipt replay changed")
	}
	if again := call(false); again.Body.String() != old.Body.String() {
		t.Fatal("old receipt projection changed on replay")
	}

	// Simulate an already-retained response from before this capability
	// existed. Do not reconstruct a missing immutable receipt field from the
	// live claim table, even when that claim still exists.
	if _, err := a.store.DB().Exec(`UPDATE receipts SET response_json=json_remove(response_json,'$.claim_generation')
 WHERE project_id=? AND operation='worker.launch.register_wake' AND target=? AND key=?`, project, spawned.LaunchID, "one-binding"); err != nil {
		t.Fatal(err)
	}
	if replay := call(true); strings.Contains(replay.Body.String(), "claim_generation") {
		t.Fatal("historical missing generation was manufactured")
	}
	if replay := call(false); replay.Body.String() != old.Body.String() {
		t.Fatal("old historical receipt projection changed")
	}
	var count int
	if err := a.store.DB().QueryRow(`SELECT count(*) FROM worker_host_wake_claims WHERE project_id=? AND worker_id=? AND generation=?`,
		project, spawned.WorkerID, generation).Scan(&count); err != nil || count != 1 {
		t.Fatal("replaying receipt changed actual wake binding", err)
	}
}
