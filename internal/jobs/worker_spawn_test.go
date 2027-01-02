package jobs_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestWorkerSpawnProvisionClaimAndReplay(t *testing.T) {
	a, project, writer, _, dispatcher, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	req := workerspawn.Request{WorkerType: "temporary", Name: "New Claude worker", RoleBrief: "Build the assigned feature.", Title: "Implement a feature",
		Brief: "Private job brief", Host: "DevHost", Kind: "claude",
		Model: "sonnet[1m]", Effort: "high", PermissionMode: "acceptEdits", ExtraInstructions: "Use a worktree."}
	spawn := func(key string, want int) workerspawn.Receipt {
		t.Helper()
		response := a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, key, req)
		progressOK(t, response, want)
		var result workerspawn.Receipt
		if want == 200 {
			decodeResponse(t, response, &result)
			if strings.Contains(response.Body.String(), req.Brief) || strings.Contains(response.Body.String(), req.ExtraInstructions) {
				t.Fatal("spawn receipt includes private task text")
			}
		}
		return result
	}
	reader := a.grant(project, "spawn-reader", "read")
	progressOK(t, a.callWorker("POST", base+"/workers/spawn", reader, dispatcher, "no-permission", req), 403)
	for _, kind := range []string{"codex", "claude"} {
		for _, missing := range []string{"model", "effort", "worker_type"} {
			incomplete, want := req, workerspawn.ModelRequired
			incomplete.Kind = kind
			switch missing {
			case "model":
				incomplete.Model = ""
			case "effort":
				incomplete.Effort, want = "", workerspawn.EffortRequired
			case "worker_type":
				incomplete.WorkerType, want = "", "Choose worker_type temporary or permanent."
			}
			refused := a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, "no-"+missing+"-"+kind, incomplete)
			progressOK(t, refused, 400)
			if !strings.Contains(refused.Body.String(), want) {
				t.Fatalf("%s refusal does not ask for the %s", kind, missing)
			}
		}
	}
	before := spawn("spawn", 200)
	if before.State != "pending" || before.Kind != "claude" || before.Host != "devhost" || before.JobID == "" || before.WorkerID == "" {
		t.Fatal(before)
	}
	if got := spawn("spawn", 200); got != before {
		t.Fatal(got)
	}
	req.ExtraInstructions = "Changed"
	spawn("spawn", 409)
	req.ExtraInstructions = "Use a worktree."
	var job client.Job
	decodeResponse(t, a.call("GET", base+"/jobs/"+before.JobID, writer, "", nil), &job)
	if job.WorkerID != before.WorkerID || job.Brief != req.Brief {
		t.Fatalf("unexpected assignment %+v", job)
	}
	var role client.RoleBrief
	decodeResponse(t, a.call("GET", base+"/workers/"+before.WorkerID+"/role-brief", writer, "", nil), &role)
	if role.Body != req.RoleBrief || role.Revision != 1 {
		t.Fatal(role)
	}
	// A held computer waits in act mode. Switching the setting to report-only
	// must release the pending launch even if the helper never reports again.
	opvars.Register(a.mux, a.store)
	setSteps := func(value string, revision int) {
		t.Helper()
		progressOK(t, a.call("PUT", base+"/settings/"+settingsmodel.ComputerSteps, a.admin, "steps-"+value, map[string]any{
			"scope": "project", "value": value, "expected_revision": revision,
		}), 200)
	}
	setSteps(settingsmodel.Act, 0)
	const record = `{"episode":"retained","pending":["synthetic"]}`
	if _, err := a.store.DB().Exec(`INSERT INTO computers(project_id,host,held,record_json) VALUES(?,'devhost',1,?)`, project, record); err != nil {
		t.Fatal(err)
	}
	poll := func() *httptest.ResponseRecorder {
		t.Helper()
		short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		waiting := httptest.NewRequestWithContext(short, "GET", base+"/wake/launches/next?host=DevHost", nil)
		waiting.Header.Set("Authorization", "Bearer "+a.admin)
		out := httptest.NewRecorder()
		a.mux.ServeHTTP(out, waiting)
		return out
	}
	expectHeld := func() {
		t.Helper()
		if out := poll(); strings.Contains(out.Body.String(), before.LaunchID) {
			t.Fatal("a launch was offered to a computer that is held")
		}
	}
	expectOffered := func() {
		t.Helper()
		out := poll()
		progressOK(t, out, 200)
		var next map[string]string
		decodeResponse(t, out, &next)
		if next["launch_id"] != before.LaunchID || len(next) != 1 {
			t.Fatal(next)
		}
	}
	expectHeld()
	setSteps(settingsmodel.ReportOnly, 1)
	expectOffered()
	var held int
	var retained string
	if err := a.store.DB().QueryRow(`SELECT held,record_json FROM computers WHERE project_id=? AND host='devhost'`, project).Scan(&held, &retained); err != nil || held != 1 || retained != record {
		t.Fatalf("admission changed recorded episode: held=%d record=%q err=%v", held, retained, err)
	}
	// A legacy key collision makes the typed setting unreadable. Preserve the
	// previous persisted admission decision rather than guessing report-only.
	if _, err := a.store.DB().Exec(`INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES(?,?,1,'report','old-operator','2026-12-12T00:00:00Z')`, project, settingsmodel.ComputerSteps); err != nil {
		t.Fatal(err)
	}
	expectHeld()
	if _, err := a.store.DB().Exec(`UPDATE computers SET held=0 WHERE project_id=?`, project); err != nil {
		t.Fatal(err)
	}
	expectOffered()

	launchPath := base + "/wake/launches/" + before.LaunchID
	claim := func(token, host, key string, want int) workerspawn.Claim {
		t.Helper()
		response := a.call("POST", launchPath+"/claim", token, key, map[string]string{"host": host})
		progressOK(t, response, want)
		var out workerspawn.Claim
		if want == 200 {
			decodeResponse(t, response, &out)
		}
		return out
	}
	claim(writer, "devhost", "forbidden", 403)
	if foreign := claim(a.admin, "another-host", "foreign-host", 200); foreign.Launch != nil {
		t.Fatal("wrong host obtained the launch")
	}
	type claimed struct {
		key   string
		value workerspawn.Claim
	}
	claims := make(chan claimed, 2)
	var both sync.WaitGroup
	for _, key := range []string{"helper-a", "helper-b"} {
		both.Go(func() { claims <- claimed{key, claim(a.admin, "devhost", key, 200)} })
	}
	both.Wait()
	close(claims)
	var acquired claimed
	for result := range claims {
		if result.value.Launch != nil {
			if acquired.value.Launch != nil {
				t.Fatal("both helpers received a launch")
			}
			acquired = result
		}
	}
	launched := acquired.value.Launch
	if acquired.value.Assignment != nil {
		t.Fatal("legacy host claim response must not include new assignment metadata")
	}
	if launched == nil || launched.Kind != req.Kind || launched.PermissionMode != req.PermissionMode ||
		launched.Model != req.Model || launched.Effort != req.Effort {
		t.Fatal(launched)
	}
	for _, expected := range []string{dispatcher, before.WorkerID, before.JobID, project, "doctor", "worker_wake_location_claim", "$CLAUDE_CODE_SESSION_ID", `host "devhost"`, "job_read", "job_update", "worker_startup_receipt", before.LaunchID, "create your own worktree from inside this checkout", "inbox_send", req.ExtraInstructions} {
		if !strings.Contains(launched.Message, expected) {
			t.Fatalf("first message missing %q", expected)
		}
	}
	if recovered := claim(a.admin, "devhost", acquired.key, 200); recovered.Launch == nil || *recovered.Launch != *launched {
		t.Fatal("an exact-key claim retry lost its original launch")
	}
	if got := spawn("spawn", 200); got.State != "claimed" || got.LaunchID != before.LaunchID {
		t.Fatal(got)
	}

	finish := workerspawn.Finish{Host: "DevHost", Claim: acquired.key, ChatID: "01a1fb81-dc7a-7f33-bdee-000000000009"}
	wrong := finish
	wrong.Claim = "unrelated-claim"
	progressOK(t, a.call("POST", launchPath+"/finish", a.admin, "finish-wrong", wrong), 409)
	wake := base + "/workers/" + before.WorkerID + "/wake-location"
	progressOK(t, a.callWorker("PUT", wake, writer, before.WorkerID, "claim-before-finish", map[string]string{
		"kind": "claude", "host": "devhost", "target": finish.ChatID,
	}), 200)
	receiptPath := base + "/workers/launches/" + before.LaunchID + "/startup-receipt"
	progressOK(t, a.callWorker("POST", receiptPath, writer, dispatcher, "wrong-worker-startup", struct{}{}), 404)
	startup := a.callWorker("POST", receiptPath, writer, before.WorkerID, "startup", struct{}{})
	progressOK(t, startup, 200)
	replay := a.callWorker("POST", receiptPath, writer, before.WorkerID, "startup", struct{}{})
	if replay.Code != 200 || startup.Body.String() != replay.Body.String() {
		t.Fatal("startup exact-key replay changed outcome")
	}
	var location client.WakeLocation
	decodeResponse(t, a.call("GET", wake, writer, "", nil), &location)
	if location.Kind != "claude" || location.Target != finish.ChatID || !location.HostWake {
		t.Fatal(location)
	}
	for range 2 {
		progressOK(t, a.call("POST", launchPath+"/finish", a.admin, "finish", finish), 200)
	}
	after := spawn("spawn", 200)
	if after.WorkerID != before.WorkerID || after.JobID != before.JobID || after.LaunchID != before.LaunchID ||
		after.State != "started" || after.ChatID != finish.ChatID {
		t.Fatal(after)
	}
}

func TestWorkerSpawnExistingJobGuardAndReassignmentBeforeLaunch(t *testing.T) {
	a, project, writer, initialWorker, _, jobID, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	progressOK(t, a.call("PATCH", base+"/jobs/"+jobID, writer, "advance-revision", map[string]any{
		"expected_revision": 1, "title": "Changed by another worker",
	}), 200)
	req := workerspawn.Request{WorkerType: "temporary", Name: "New Codex worker", RoleBrief: "Handle this job.",
		JobID: jobID, ExpectedRevision: 1, Kind: "codex", Host: "fixture", Model: "fixture-model", Effort: "high"}
	progressOK(t, a.call("POST", base+"/workers/spawn", a.admin, "stale", req), 409)
	req.ExpectedRevision = 2
	original := a.call("POST", base+"/workers/spawn", a.admin, "existing", req)
	progressOK(t, original, 200)
	var receipt workerspawn.Receipt
	decodeResponse(t, original, &receipt)
	var message string
	if err := a.store.DB().QueryRow(`SELECT json_extract(launch_json,'$.message') FROM worker_launches WHERE id=?`, receipt.LaunchID).Scan(&message); err != nil ||
		!strings.Contains(message, workerspawn.ChatIDPlaceholder) || strings.Contains(message, "$CODEX_THREAD_ID") {
		t.Fatalf("Codex first message must leave the chat ID to the launcher: %v", err)
	}
	if receipt.JobID != jobID || receipt.WorkerID == initialWorker {
		t.Fatal(receipt)
	}
	progressOK(t, a.call("PATCH", base+"/jobs/"+jobID, writer, "reassigned-after-spawn", map[string]any{
		"expected_revision": 3, "worker_id": initialWorker,
	}), 200)
	result := a.call("POST", base+"/wake/launches/"+receipt.LaunchID+"/claim", a.admin, "local-host", map[string]string{"host": "fixture"})
	progressOK(t, result, 200)
	var claim workerspawn.Claim
	if json.Unmarshal(result.Body.Bytes(), &claim) != nil || claim.Launch != nil {
		t.Fatal("superseded worker received launch input")
	}
	decodeResponse(t, a.call("POST", base+"/workers/spawn", a.admin, "existing", req), &receipt)
	if receipt.State != "failed" || receipt.Reason != "worker_or_job_unavailable" {
		t.Fatal(receipt)
	}
}

func TestFreshLaunchWakeRegistrationBindsClaimAndAssignment(t *testing.T) {
	a, project, writer, _, dispatcher, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	req := workerspawn.Request{WorkerType: "temporary", Name: "Fresh worker", RoleBrief: "Follow assigned brief.", Title: "Bound task", Brief: "Private", Host: "devhost", Kind: "codex", Model: "fixture-model", Effort: "high"}
	var spawned workerspawn.Receipt
	decodeResponse(t, a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, "fresh-wake-spawn", req), &spawned)
	path := base + "/wake/launches/" + spawned.LaunchID
	var claim workerspawn.Claim
	decodeResponse(t, a.call("POST", path+"/claim-verified", a.admin, "native-claim", map[string]string{"host": "devhost"}), &claim)
	if claim.Assignment == nil || claim.Assignment.WorkerID != spawned.WorkerID || claim.Assignment.JobID != spawned.JobID {
		t.Fatal(claim.Assignment)
	}
	register := workerspawn.WakeRegistration{Host: "devhost", Claim: "native-claim", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000101", ExpectedJobRevision: claim.Assignment.Revision}
	progressOK(t, a.call("POST", path+"/register-wake", writer, "writer-refused", register), 403)
	anotherManager := a.grant(project, "another-authorized-host", "manage")
	progressOK(t, a.call("POST", path+"/register-wake", anotherManager, "another-principal", register), 409)
	wrong := register
	wrong.Host = "another-host"
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "host-refused", wrong), 409)
	wrong = register
	wrong.ExpectedJobRevision++
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "stale-refused", wrong), 409)
	got := a.call("POST", path+"/register-wake", a.admin, "one-binding", register)
	progressOK(t, got, 200)
	var loc client.WakeLocation
	decodeResponse(t, got, &loc)
	if loc.WorkerID != spawned.WorkerID || loc.Target != register.ChatID || !loc.HostWake || loc.Revision != 1 {
		t.Fatal(loc)
	}
	var generation string
	if err := a.store.DB().QueryRow("SELECT CAST(generation AS TEXT) FROM worker_host_wake_claims WHERE project_id=? AND worker_id=?", project, spawned.WorkerID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	wakeRoute := base + "/wake/claims/" + spawned.WorkerID + "?host=devhost&generation=" + generation
	progressOK(t, a.call("GET", wakeRoute, a.admin, "", nil), 404)
	replay := a.call("POST", path+"/register-wake", a.admin, "one-binding", register)
	progressOK(t, replay, 200)
	if replay.Body.String() != got.Body.String() {
		t.Fatal("registration replay changed")
	}
	wrong = register
	wrong.ChatID = "01a1fb81-dc7a-7f33-bdee-000000000102"
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "replacement-refused", wrong), 409)
	progressOK(t, a.call("POST", path+"/finish", a.admin, "wrong-chat", workerspawn.Finish{Host: "devhost", Claim: "native-claim", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000102"}), 409)
	receipt := base + "/workers/launches/" + spawned.LaunchID + "/startup-receipt"
	progressOK(t, a.callWorker("POST", receipt, writer, dispatcher, "wrong-worker", struct{}{}), 404)
	progressOK(t, a.call("POST", path+"/finish", a.admin, "correct-chat", workerspawn.Finish{Host: "devhost", Claim: "native-claim", ChatID: register.ChatID}), 200)
	// A provider turn acknowledgment is not a worker-side startup receipt.
	progressOK(t, a.call("GET", wakeRoute, a.admin, "", nil), 404)
	progressOK(t, a.callWorker("POST", receipt, writer, spawned.WorkerID, "exact-worker", struct{}{}), 200)
	progressOK(t, a.call("GET", wakeRoute, a.admin, "", nil), 200)
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "one-binding", register), 409)
	if _, err := a.store.DB().Exec("UPDATE jobs SET revision=revision+1 WHERE project_id=? AND id=?", project, spawned.JobID); err != nil {
		t.Fatal(err)
	}
	progressOK(t, a.call("GET", wakeRoute, a.admin, "", nil), 404)
	progressOK(t, a.callWorker("POST", receipt, writer, spawned.WorkerID, "exact-worker", struct{}{}), 409)
	if _, err := a.store.DB().Exec("UPDATE jobs SET revision=revision-1 WHERE project_id=? AND id=?", project, spawned.JobID); err != nil {
		t.Fatal(err)
	}
	progressOK(t, a.call("GET", wakeRoute, a.admin, "", nil), 200)
	if _, err := a.store.DB().Exec("INSERT INTO worker_retirements(project_id,worker_id,retired_at,actor_id) VALUES(?,?,CURRENT_TIMESTAMP,?)", project, spawned.WorkerID, dispatcher); err != nil {
		t.Fatal(err)
	}
	progressOK(t, a.call("GET", wakeRoute, a.admin, "", nil), 404)
}

func TestFreshLaunchWakeReplayRechecksChangedAssignment(t *testing.T) {
	a, project, writer, _, dispatcher, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	var spawned workerspawn.Receipt
	decodeResponse(t, a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, "spawn-stale-registration", workerspawn.Request{
		WorkerType: "temporary", Name: "Change worker", RoleBrief: "Read exact brief.", Title: "Valid fixture", Brief: "Only the test.", Host: "devhost", Kind: "codex", Model: "fixture-model", Effort: "high"}), &spawned)
	path := base + "/wake/launches/" + spawned.LaunchID
	var claim workerspawn.Claim
	decodeResponse(t, a.call("POST", path+"/claim-verified", a.admin, "claim-stale", map[string]string{"host": "devhost"}), &claim)
	if claim.Assignment == nil {
		t.Fatal("claim did not bind an exact assignment")
	}
	register := workerspawn.WakeRegistration{Host: "devhost", Claim: "claim-stale", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000103", ExpectedJobRevision: claim.Assignment.Revision}
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "first-registered", register), 200)
	progressOK(t, a.callWorker("PATCH", base+"/jobs/"+spawned.JobID, writer, dispatcher, "assignment-change", map[string]any{
		"expected_revision": claim.Assignment.Revision, "worker_id": dispatcher}), 200)
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "first-registered", register), 409)
}

func TestExistingWorkerLaunchNeverQueuesAndStaleWorkerStartupRefuses(t *testing.T) {
	a, project, writer, _, dispatcher, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	var created receipt
	decodeResponse(t, a.callWorker("POST", base+"/jobs", writer, dispatcher, "existing-launch-job",
		map[string]any{"title": "Existing assignment", "brief": "Fixture is not prompt payload.", "worker_id": dispatcher, "status": "active"}), &created)
	if created.Revision < 1 {
		t.Fatal(created)
	}
	req := workerspawn.ExistingLaunch{Host: "devhost", Assignment: workerspawn.Assignment{WorkerID: dispatcher, JobID: created.ID, Revision: created.Revision}}
	id := "worker_launch_1234567890123456"
	path := base + "/wake/launches/" + id
	progressOK(t, a.call("POST", path+"/claim-existing", writer, "manual-claim", req), 403)
	got := a.call("POST", path+"/claim-existing", a.admin, "manual-claim", req)
	progressOK(t, got, 200)
	var out workerspawn.Assignment
	decodeResponse(t, got, &out)
	if out != req.Assignment {
		t.Fatal(out)
	}
	var state string
	if err := a.store.DB().QueryRow("SELECT state FROM worker_launches WHERE id=?", id).Scan(&state); err != nil || state != "claimed" {
		t.Fatal(state, err)
	}
	var auto workerspawn.Claim
	decodeResponse(t, a.call("POST", path+"/claim", a.admin, "automatic-claim", map[string]string{"host": "devhost"}), &auto)
	if auto.Launch != nil {
		t.Fatal("automatic helper acquired an explicit manual launch")
	}
	duplicate := base + "/wake/launches/worker_launch_6543210987654321/claim-existing"
	progressOK(t, a.call("POST", duplicate, a.admin, "duplicate-manual", req), 409)
	reg := workerspawn.WakeRegistration{Host: "devhost", Claim: "manual-claim", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000104", ExpectedJobRevision: created.Revision}
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "manual-register", reg), 200)
	startup := base + "/workers/launches/" + id + "/startup-receipt"
	progressOK(t, a.callWorker("POST", startup, writer, dispatcher, "one-worker-startup", struct{}{}), 200)
	progressOK(t, a.callWorker("PATCH", base+"/jobs/"+created.ID, writer, dispatcher, "revision-moved",
		map[string]any{"expected_revision": created.Revision, "title": "Revised assignment"}), 200)
	progressOK(t, a.callWorker("POST", base+"/workers/launches/"+id+"/startup-receipt", writer, dispatcher, "stale-startup", struct{}{}), 409)
	progressOK(t, a.callWorker("POST", startup, writer, dispatcher, "one-worker-startup", struct{}{}), 409)
	progressOK(t, a.call("POST", path+"/finish", a.admin, "stale-finish", workerspawn.Finish{Host: "devhost", Claim: "manual-claim", ChatID: "01a1fb81-dc7a-7f33-bdee-000000000104"}), 409)
	progressOK(t, a.call("POST", path+"/register-wake", a.admin, "manual-register", reg), 409)
}

func TestWorkerLaunchReportsStartedSettings(t *testing.T) {
	a, project, writer, _, dispatcher, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	for _, tc := range []struct{ name, model, reason, state, chat string }{
		{"matching", "asked-model", "", "started", "01a1fb81-dc7a-7f33-bdee-000000000105"},
		{"mismatched", "host-default", workerspawn.SettingsMismatch, "failed", "01a1fb81-dc7a-7f33-bdee-000000000106"},
	} {
		req := workerspawn.Request{WorkerType: "temporary", Name: tc.name, RoleBrief: "Follow the brief.", Title: tc.name, Brief: "Only the test.",
			Host: "devhost", Kind: "codex", Model: "asked-model", Effort: "low"}
		var spawned workerspawn.Receipt
		decodeResponse(t, a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, tc.name, req), &spawned)
		path := base + "/wake/launches/" + spawned.LaunchID
		progressOK(t, a.call("POST", path+"/claim", a.admin, "claim-"+tc.name, map[string]string{"host": "devhost"}), 200)
		progressOK(t, a.call("POST", path+"/finish", a.admin, "finish-"+tc.name, workerspawn.Finish{Host: "devhost", Claim: "claim-" + tc.name,
			ChatID: tc.chat, Reason: tc.reason, StartedModel: tc.model, StartedEffort: "low"}), 200)
		decodeResponse(t, a.callWorker("POST", base+"/workers/spawn", writer, dispatcher, tc.name, req), &spawned)
		if spawned.State != tc.state || spawned.Reason != tc.reason || spawned.StartedModel != tc.model || spawned.StartedEffort != "low" || spawned.ChatID != tc.chat {
			t.Fatalf("%s: %+v", tc.name, spawned)
		}
	}
}

func TestExistingLaunchKeepsPreviousOutcome(t *testing.T) {
	a, project, writer, _, worker, _, _ := primaryFixture(t)
	base := "/api/v1/projects/" + project
	var job receipt
	decodeResponse(t, a.callWorker("POST", base+"/jobs", writer, worker, "manual-job",
		map[string]any{"title": "Manual", "brief": "Assigned", "worker_id": worker, "status": "active"}), &job)
	req := workerspawn.ExistingLaunch{Host: "devhost", Assignment: workerspawn.Assignment{WorkerID: worker, JobID: job.ID, Revision: job.Revision}}
	path := base + "/wake/launches/worker_launch_1234567890123456/claim-existing"
	progressOK(t, a.call("POST", path, a.admin, "original", req), 200)
	for _, tc := range []struct{ state, want string }{
		{"claimed", "Wait for its result"},
		{"failed", "new worker"},
		{"started", "Resume that chat"},
		{"unknown", "Check the host"},
	} {
		if _, err := a.store.DB().Exec("UPDATE worker_launches SET state=? WHERE project_id=? AND worker_id=?", tc.state, project, worker); err != nil {
			t.Fatal(err)
		}
		resp := a.call("POST", base+"/wake/launches/worker_launch_6543210987654321/claim-existing", a.admin, "duplicate-"+tc.state, req)
		progressOK(t, resp, 409)
		if !strings.Contains(resp.Body.String(), tc.want) {
			t.Fatal(resp.Body.String())
		}
		progressOK(t, a.call("POST", path, a.admin, "original", req), 200)
	}
}
