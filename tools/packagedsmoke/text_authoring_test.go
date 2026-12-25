//go:build packaged_smoke

package packagedsmoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/privateartifact"
	"github.com/FireController-FireDevOps/FireController/internal/publicsitemodel"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func isMapUpdateReceipt(data []byte, entryID string, revision int64) bool {
	var receipt client.ProjectMapReceipt
	return json.Unmarshal(data, &receipt) == nil &&
		receipt.ID == entryID && receipt.Revision == revision && receipt.Outcome == "updated"
}

func TestPackagedMapUpdateReceiptShape(t *testing.T) {
	for _, fixture := range []struct {
		body     string
		revision int64
	}{
		{`{"id":"entry_fixture","revision":2,"outcome":"updated"}`, 2},
		{`{"outcome":"updated","revision":3,"id":"entry_fixture"}`, 3},
	} {
		if !isMapUpdateReceipt([]byte(fixture.body), "entry_fixture", fixture.revision) {
			t.Fatal("expected successful Map update receipt was not recognized")
		}
	}
}

func isPublicationApplyReceipt(data []byte, revision int64) bool {
	var receipt client.PublicationReceipt
	return json.Unmarshal(data, &receipt) == nil &&
		receipt.Revision == revision && receipt.Outcome == "updated"
}

func TestPackagedPublicationReplayReceiptShape(t *testing.T) {
	if !isPublicationApplyReceipt([]byte(`{"revision":2,"outcome":"updated"}`), 2) {
		t.Fatal("expected successful publication apply receipt was not recognized")
	}
}

// Small edits travel as small edits, while explicit publication still pins the
// selected audience-facing revision. All executable traffic is synthetic local
// traffic; the test never builds binaries or borrows an installed profile.
func TestPackagedTextAuthoringSmoke(t *testing.T) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	private := privateFixtureDirectory(t)
	if os.Chmod(private, 0700) != nil {
		t.Fatal("private text authoring fixture unavailable")
	}
	binDir := os.Getenv("FC_SMOKE_BIN_DIR")
	if binDir == "" {
		binDir, _ = filepath.Abs("../../bin")
	}
	if !filepath.IsAbs(binDir) {
		t.Fatal("absolute packaged binary directory required")
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	fc, fcd, fcmcp := filepath.Join(binDir, "fc"+suffix), filepath.Join(binDir, "fcd"+suffix), filepath.Join(binDir, "fcmcp"+suffix)
	hashes := map[string][32]byte{fc: binaryHash(t, fc), fcd: binaryHash(t, fcd), fcmcp: binaryHash(t, fcmcp)}
	t.Cleanup(func() {
		for file, hash := range hashes {
			if binaryHash(t, file) != hash {
				t.Error("packaged input changed")
			}
		}
	})
	var external, patchCalls, patchBytes atomic.Int64
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { external.Add(1); w.WriteHeader(502) }))
	t.Cleanup(deny.Close)
	env := []string{"HOME=" + private, "USERPROFILE=" + private, "TMPDIR=" + private, "TMP=" + private, "TEMP=" + private, "PATH=", "HTTP_PROXY=" + deny.URL, "HTTPS_PROXY=" + deny.URL, "NO_PROXY=127.0.0.1,localhost"}
	for _, key := range []string{"SYSTEMROOT", "WINDIR"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	data := filepath.Join(private, "data")
	bootstrap := startDaemon(t, ctx, fcd, data, env)
	adminFile := filepath.Join(data, "bootstrap-admin.token")
	token, err := os.ReadFile(adminFile)
	if err != nil {
		t.Fatal("bootstrap credential unavailable")
	}
	bootstrap.stop(t)
	project, worker, _, _ := seedAccess(t, ctx, data, bootstrap.instance, strings.TrimSpace(string(token)), private)
	daemon := startDaemon(t, ctx, fcd, data, env)
	target, _ := url.Parse("http://" + daemon.address)
	proxy := httputil.NewSingleHostReverseProxy(target)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/map/entries/") {
			patchCalls.Add(1)
			body, readErr := io.ReadAll(io.LimitReader(r.Body, 1025))
			r.Body.Close()
			if readErr != nil || len(body) > 1024 || bytes.Contains(body, []byte("UNCHANGED_DESCRIPTION")) || bytes.Contains(body, []byte("UNCHANGED_WHERE")) {
				w.WriteHeader(413)
				return
			}
			field := map[string]string{
				"authoring-map-update": "next", "authoring-stale": "next",
				"authoring-phase-loss": "phases", "authoring-mcp-state": "state",
				"authoring-map-clear": "next", "authoring-map-unselected": "description",
			}[r.Header.Get("Idempotency-Key")]
			var payload struct {
				Changes map[string]json.RawMessage `json:"changes"`
			}
			if field == "" || json.Unmarshal(body, &payload) != nil || len(payload.Changes) != 1 || payload.Changes[field] == nil {
				t.Error("unexpected fields in partial Map update")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			patchBytes.Add(int64(len(body)))
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { gateway.CloseClientConnections(); gateway.Close() })
	stopRedirect := func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	gatewayClient := *gateway.Client()
	gatewayClient.CheckRedirect = stopRedirect
	publicClient := &http.Client{CheckRedirect: stopRedirect}
	profiles := filepath.Join(private, "admin.json")
	base := []string{"--profiles-file", profiles, "--profile", "admin"}
	type problemEnvelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	call := func(args ...string) json.RawMessage {
		t.Helper()
		bounded, stop := context.WithTimeout(ctx, stepTimeout)
		defer stop()
		command := exec.CommandContext(bounded, fc, append(append([]string{}, base...), args...)...)
		command.Env = env
		command.WaitDelay = time.Second
		out, diagnostic := &boundedOutput{}, &boundedOutput{}
		command.Stdout, command.Stderr = out, diagnostic
		if command.Run() != nil || diagnostic.len() != 0 || out.len() > 64<<10 || !json.Valid(out.bytes()) {
			var problem problemEnvelope
			_ = json.Unmarshal(diagnostic.bytes(), &problem)
			switch problem.Error.Code {
			case "invalid_publication_file", "publication_unavailable", "invalid_request", "publication_source_unavailable", "publication_invalid", "not_found", "authorization_required", "forbidden", "publication_revision_conflict", "invalid_response", "command_invalid", "usage_invalid":
				t.Fatalf("packaged authoring command %s %s refused: %s", args[0], args[1], problem.Error.Code)
			}
			t.Fatalf("packaged authoring command %s %s failed", args[0], args[1])
		}
		body := out.bytes()
		if bytes.Contains(body, bytes.TrimSpace(token)) {
			t.Fatal("credential disclosed")
		}
		return body
	}
	refuse := func(expectedCode string, args ...string) {
		t.Helper()
		bounded, stop := context.WithTimeout(ctx, stepTimeout)
		defer stop()
		command := exec.CommandContext(bounded, fc, append(append([]string{}, base...), args...)...)
		command.Env = env
		command.WaitDelay = time.Second
		out, diagnostic := &boundedOutput{}, &boundedOutput{}
		command.Stdout, command.Stderr = out, diagnostic
		var problem problemEnvelope
		if command.Run() == nil || out.len() != 0 || diagnostic.len() > 4096 ||
			bytes.Contains(diagnostic.bytes(), bytes.TrimSpace(token)) ||
			json.Unmarshal(diagnostic.bytes(), &problem) != nil || problem.Error.Code != expectedCode {
			t.Fatalf("guarded %s %s refusal did not report %s", args[0], args[1], expectedCode)
		}
	}
	write := func(name string, value any) string {
		t.Helper()
		body, e := json.Marshal(value)
		file := filepath.Join(private, name)
		if e != nil || os.WriteFile(file, body, 0600) != nil {
			t.Fatal("private authoring document unavailable")
		}
		return file
	}
	call("profile", "create", "--server", gateway.URL, "--instance", daemon.instance, "--project", project, "--worker", worker, "--credential-file", adminFile)
	entry := client.ProjectMapEditable{Kind: "workstream", Title: "Selected roadmap", Description: strings.Repeat("UNCHANGED_DESCRIPTION ", 240), Where: strings.Repeat("UNCHANGED_WHERE ", 280), Next: "Old next milestone", State: "Building", Phases: []client.ProjectMapPhase{{ID: "foundation", Name: "Foundation", State: "Active"}}, Links: []client.ProjectMapLink{}}
	var created client.ProjectMapReceipt
	decode(t, call("map", "create", "--file", write("entry.json", entry), "--key", "authoring-map-create"), &created)
	var job struct {
		ID string `json:"id"`
	}
	decode(t, call("jobs", "create", "--title", "Selected job", "--brief", "PRIVATE_BRIEF_ORIGINAL", "--worker", worker, "--key", "authoring-job-create"), &job)
	setSummary := func(expected, revision int, title, body, key string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"expected_job_revision": expected, "expected_revision": revision, "title": title, "body": body})
		request, e := http.NewRequestWithContext(ctx, http.MethodPut, gateway.URL+"/api/v1/projects/"+project+"/jobs/"+job.ID+"/summary", bytes.NewReader(payload))
		if e != nil {
			t.Fatal("summary fixture request unavailable")
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		request.Header.Set("X-FC-Instance", daemon.instance)
		request.Header.Set("X-FC-Worker", worker)
		request.Header.Set("Idempotency-Key", key)
		response, e := gatewayClient.Do(request)
		if e != nil {
			t.Fatal("summary fixture request failed")
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("summary fixture refused: %d", response.StatusCode)
		}
	}

	setSummary(1, 0, "APPROVED_SUMMARY_ONE", "Approved audience prose", "authoring-summary-one")
	manifest := publicsitemodel.Manifest{Slug: "authoring-smoke", Description: "Original project introduction", ProjectMap: []publicsitemodel.Card{{Key: "editorial", Title: "Unrelated editorial card", Description: "Keep independent editorial content", Links: []publicsitemodel.Link{}}}, JobRefs: []publicsitemodel.JobRef{{Key: "selected_job", JobID: job.ID, SummaryRevision: 1}}, MapRefs: []publicsitemodel.MapRef{{Key: "selected_map", EntryID: created.ID, Revision: 1}}}
	manifest.Presentation.Name = "Authoring fixture"
	canonical, e := publicsitemodel.NormalizeManifest(manifest)
	if e != nil {
		t.Fatal("initial publication fixture invalid")
	}
	input := client.PublicationInput{ExpectedRevision: 0, Enabled: true, Manifest: canonical}
	initialFile := write("initial-publication.json", input)
	var initialPreview client.PublicationPreview
	decode(t, call("publication", "preview", "--file", initialFile), &initialPreview)
	call("publication", "apply", "--file", initialFile, "--preview-sha256", initialPreview.SHA256, "--key", "authoring-publish-initial")

	// CLI and SDK MCP transmit only the changed fields. Exact replay remains
	// recoverable after later changes; stale requests cannot erase their peers.
	patch := write("next-change.json", map[string]any{"next": "One new milestone"})
	args := []string{"map", "update", created.ID, "--file", patch, "--expect-revision", "1", "--key", "authoring-map-update"}
	firstReceipt := call(args...)
	if !isMapUpdateReceipt(firstReceipt, created.ID, 2) {
		t.Fatal("CLI Map update did not return the expected ID, revision and outcome")
	}
	if !bytes.Equal(firstReceipt, call(args...)) || len(firstReceipt) > 512 {
		t.Fatal("compact map update replay failed")
	}
	var updated client.ProjectMapEntry
	decode(t, call("map", "read", created.ID), &updated)
	if updated.Revision != 2 || updated.Title != entry.Title || updated.Description != entry.Description || updated.Where != entry.Where || updated.Next != "One new milestone" || !reflect.DeepEqual(updated.Phases, entry.Phases) || updated.Kind != entry.Kind {
		t.Fatal("one-field edit did not preserve omitted source")
	}
	refuse("revision_conflict", "map", "update", created.ID, "--file", patch, "--expect-revision", "1", "--key", "authoring-stale")
	refuse("validation_failed", "map", "update", created.ID, "--file", write("phase-loss.json", map[string]any{"phases": []any{}}), "--expect-revision", "2", "--key", "authoring-phase-loss")
	command := exec.CommandContext(ctx, fcmcp, base...)
	command.Env = env
	mcpStderr := &boundedOutput{}
	command.Stderr = mcpStderr
	sdk := mcp.NewClient(&mcp.Implementation{Name: "text-authoring-smoke", Version: "1"}, nil)
	bounded, stop := context.WithTimeout(ctx, stepTimeout)
	session, err := sdk.Connect(bounded, &mcp.CommandTransport{Command: command, TerminateDuration: time.Second}, nil)
	stop()
	if err != nil {
		if command.Process != nil && command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
		t.Fatal("actual authoring MCP initialization failed")
	}
	var closeOnce sync.Once
	closeDone := make(chan struct{})
	var closeErr error
	closeMCP := func() {
		closeOnce.Do(func() { go func() { closeErr = session.Close(); close(closeDone) }() })
		select {
		case <-closeDone:
			if closeErr != nil || mcpStderr.len() != 0 || command.ProcessState == nil || !command.ProcessState.Success() {
				t.Error("actual authoring MCP did not join cleanly")
			}
		case <-time.After(stepTimeout):
			_ = command.Process.Kill()
			select {
			case <-closeDone:
			case <-time.After(time.Second):
				t.Error("owned authoring MCP did not join after kill")
			}
			t.Error("authoring MCP shutdown exceeded bound")
		}
	}
	t.Cleanup(closeMCP)
	bounded, stop = context.WithTimeout(ctx, stepTimeout)
	result, err := session.CallTool(bounded, &mcp.CallToolParams{Name: "map_entry_update", Arguments: map[string]any{"entry_id": created.ID, "expected_revision": 2, "changes": map[string]any{"state": "Ready"}, "idempotency_key": "authoring-mcp-state"}})
	stop()
	if err != nil || result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatal("actual authoring MCP update failed")
	}
	mcpBody, err := json.Marshal(result.StructuredContent)
	text, ok := result.Content[0].(*mcp.TextContent)
	if err != nil || !ok || !isMapUpdateReceipt(mcpBody, created.ID, 3) || !isMapUpdateReceipt([]byte(text.Text), created.ID, 3) {
		t.Fatal("MCP Map update did not return the expected ID, revision and outcome")
	}
	if !jsonEqual(mcpBody, []byte(text.Text)) || len(mcpBody) > 512 {
		t.Fatal("authoring MCP receipt is not compact matching JSON")
	}
	closeMCP()
	call("map", "update", created.ID, "--file", write("clear-next.json", map[string]any{"next": ""}), "--expect-revision", "3", "--key", "authoring-map-clear")
	decode(t, call("map", "read", created.ID), &updated)
	if updated.Revision != 4 || updated.State != "Ready" || updated.Next != "" || updated.Description != entry.Description || updated.Where != entry.Where || !reflect.DeepEqual(updated.Phases, entry.Phases) {
		t.Fatal("MCP update and explicit clear lost omitted content")
	}
	if !bytes.Equal(firstReceipt, call(args...)) {
		t.Fatal("historical partial edit replay changed receipt")
	}
	var afterReplay client.ProjectMapEntry
	decode(t, call("map", "read", created.ID), &afterReplay)
	if afterReplay.Revision != 4 || afterReplay.Next != "" || afterReplay.State != "Ready" ||
		afterReplay.Description != entry.Description || afterReplay.Where != entry.Where ||
		!reflect.DeepEqual(afterReplay.Phases, entry.Phases) {
		t.Fatal("historical replay changed current Map state")
	}
	const unpublishedMapDescription = "UNSELECTED_MAP_DESCRIPTION_FIVE"
	call("map", "update", created.ID, "--file", write("map-description-five.json", map[string]any{"description": unpublishedMapDescription}), "--expect-revision", "4", "--key", "authoring-map-unselected")
	decode(t, call("map", "read", created.ID), &updated)
	if updated.Revision != 5 || updated.Description != unpublishedMapDescription {
		t.Fatal("later unpublished map source was not installed")
	}
	call("jobs", "update", job.ID, "--expect-revision", "1", "--brief", "PRIVATE_BRIEF_NEW", "--key", "authoring-private-job")
	setSummary(2, 1, "UNSELECTED_SUMMARY_TWO", "Unselected later audience prose", "authoring-summary-two")

	// The small plan preserves unrelated approved editorial cards and exact
	// reference revisions. Preparation previews but does not publish or silently
	// pick later private/source revisions.
	selectedWorker := publicsitemodel.WorkerRef{Key: "selected_worker", WorkerID: worker, Label: "Builder"}
	planBody, err := json.Marshal(map[string]any{"expected_revision": 1, "description": "Changed introduction only", "worker_refs": map[string]any{"upsert": []publicsitemodel.WorkerRef{selectedWorker}}})
	if err != nil {
		t.Fatal("approved publication plan unavailable")
	}
	planFile, err := privateartifact.Create(private, "publication-plan-")
	if err != nil {
		t.Fatal("cannot create owner-private publication plan")
	}
	plan := planFile.Name()
	if _, err := planFile.Write(planBody); err != nil {
		planFile.Close()
		t.Fatal("cannot write approved publication plan")
	}
	if err := planFile.Close(); err != nil {
		t.Fatal("cannot close approved publication plan")
	}
	prepared := filepath.Join(private, "prepared-publication.json")
	var preparation struct {
		ExpectedRevision int64  `json:"expected_revision"`
		SHA256           string `json:"preview_sha256"`
		PreparedFile     string `json:"prepared_file"`
	}
	prepareReceipt := call("publication", "prepare", "--file", plan, "--output", prepared)
	decode(t, prepareReceipt, &preparation)
	if preparation.ExpectedRevision != 1 || len(preparation.SHA256) != 64 || preparation.PreparedFile != prepared || len(prepareReceipt) > 2048 {
		t.Fatal("publication preparation receipt invalid")
	}
	preparedFile, err := os.Open(prepared)
	if err != nil {
		t.Fatal("prepared approved file unavailable")
	}
	info, statErr := preparedFile.Stat()
	if statErr != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) ||
		!privateartifact.CheckOpenedOwnerACL(preparedFile) {
		_ = preparedFile.Close()
		t.Fatal("prepared approved file is not private")
	}
	approvedRaw, err := io.ReadAll(io.LimitReader(preparedFile, client.MaxPublicationDocumentBytes+1))
	if closeErr := preparedFile.Close(); err != nil || closeErr != nil || len(approvedRaw) > client.MaxPublicationDocumentBytes {
		t.Fatal("prepared approved file unavailable or too large")
	}
	approved, err := client.DecodePublicationInput(approvedRaw)
	if err != nil || approved.ExpectedRevision != 1 || !approved.Enabled || approved.Manifest.Slug != "authoring-smoke" || approved.Manifest.Description != "Changed introduction only" || !reflect.DeepEqual(approved.Manifest.ProjectMap, initialPreview.Manifest.ProjectMap) || !reflect.DeepEqual(approved.Manifest.JobRefs, initialPreview.Manifest.JobRefs) || !reflect.DeepEqual(approved.Manifest.MapRefs, initialPreview.Manifest.MapRefs) || !reflect.DeepEqual(approved.Manifest.WorkerRefs, []publicsitemodel.WorkerRef{selectedWorker}) {
		t.Fatal("preparation changed unrelated approved fields or pinned selections")
	}
	var config client.PublicationConfiguration
	decode(t, call("publication", "read"), &config)
	if config.Revision != 1 || config.Manifest.Description != "Original project introduction" {
		t.Fatal("prepare published before explicit apply")
	}
	refuse("prepared_file_exists", "publication", "prepare", "--file", plan, "--output", prepared)
	preserved, _ := os.ReadFile(prepared)
	if !bytes.Equal(approvedRaw, preserved) {
		t.Fatal("prepare overwrote a retained approved artifact")
	}
	applyArgs := []string{"publication", "apply", "--file", prepared, "--preview-sha256", preparation.SHA256, "--key", "authoring-prepared-apply"}
	// Discard the real executable's first successful receipt, then retry exactly
	// from the retained artifact/key/hash without preparing or publishing again.
	bounded, stop = context.WithTimeout(ctx, stepTimeout)
	lost := exec.CommandContext(bounded, fc, append(append([]string{}, base...), applyArgs...)...)
	lost.Env, lost.Stdout = env, io.Discard
	lostDiagnostic := &boundedOutput{}
	lost.Stderr = lostDiagnostic
	lostErr := lost.Run()
	stop()
	if lostErr != nil || lostDiagnostic.len() != 0 {
		t.Fatal("discarded-receipt apply did not finish")
	}
	decode(t, call("publication", "read"), &config)
	if config.Revision != 2 || config.Manifest.Description != "Changed introduction only" {
		t.Fatal("discarded-receipt apply did not commit the approved revision before replay")
	}
	recovered := call(applyArgs...)
	if !isPublicationApplyReceipt(recovered, 2) {
		t.Fatal("prepared publication replay did not recover the revision 2 apply receipt")
	}
	if !bytes.Equal(recovered, call(applyArgs...)) {
		t.Fatal("prepared publication replay changed receipt")
	}
	decode(t, call("publication", "read"), &config)
	if config.Revision != 2 {
		t.Fatal("replayed preparation created another publication revision")
	}
	staleOutput := filepath.Join(private, "stale-preparation.json")
	refuse("publication_revision_conflict", "publication", "prepare", "--file", plan, "--output", staleOutput)
	if _, statErr := os.Stat(staleOutput); !os.IsNotExist(statErr) {
		t.Fatal("stale preparation created an approval artifact")
	}
	retained, _ := os.ReadFile(prepared)
	if !bytes.Equal(retained, approvedRaw) {
		t.Fatal("apply/replay rewrote the retained approval artifact")
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+daemon.address+"/api/v1/public/projects/authoring-smoke", nil)
	response, err := publicClient.Do(request)
	if err != nil {
		t.Fatal("anonymous selected publication unavailable")
	}
	body, readErr := readAnonymousPublicationBody(response.Body)
	response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusOK {
		t.Fatal("anonymous selected publication did not return a complete bounded response")
	}
	var snapshot struct {
		Slug    string `json:"slug"`
		Content struct {
			Description string                       `json:"description"`
			WorkerLanes []publicsitemodel.WorkerLane `json:"worker_lanes"`
		} `json:"content"`
	}
	if json.Unmarshal(body, &snapshot) != nil || snapshot.Slug != "authoring-smoke" ||
		snapshot.Content.Description != "Changed introduction only" || len(snapshot.Content.WorkerLanes) != 1 ||
		snapshot.Content.WorkerLanes[0].Key != selectedWorker.Key || snapshot.Content.WorkerLanes[0].Label != selectedWorker.Label {
		t.Fatal("anonymous selected publication did not return the complete expected JSON snapshot")
	}
	if !bytes.Contains(body, []byte("APPROVED_SUMMARY_ONE")) || !bytes.Contains(body, []byte("Unrelated editorial card")) || !bytes.Contains(body, []byte("Changed introduction only")) || !bytes.Contains(body, []byte("UNCHANGED_DESCRIPTION")) {
		t.Fatal("prepared publication omitted approved content")
	}
	for _, forbidden := range []string{"PRIVATE_BRIEF_ORIGINAL", "PRIVATE_BRIEF_NEW", "UNSELECTED_SUMMARY_TWO", unpublishedMapDescription, "UNCHANGED_WHERE", project, worker, job.ID, created.ID, strings.TrimSpace(string(token))} {
		if bytes.Contains(body, []byte(forbidden)) {
			t.Fatal("anonymous publication leaked private or unselected content")
		}
	}
	if external.Load() != 0 || patchCalls.Load() != 8 {
		t.Fatal("authoring workload made external traffic or changed the exact PATCH count")
	}
	daemon.stop(t)
	if t.Failed() {
		return
	}
	t.Logf("packaged text authoring passed: elapsed=%s map_patch_calls=%d map_patch_bytes=%d unchanged_description_bytes=%d unchanged_where_bytes=%d prepare_receipt_bytes=%d publication_revision=%s discarded_receipt_replay=true official_sdk_mcp=true external=0 owned_processes=0", time.Since(started).Round(time.Millisecond), patchCalls.Load(), patchBytes.Load(), len(entry.Description), len(entry.Where), len(prepareReceipt), strconv.FormatInt(config.Revision, 10))
}

const maxAnonymousPublicationBody = 64 << 10

func readAnonymousPublicationBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxAnonymousPublicationBody+1))
	if err != nil || len(data) > maxAnonymousPublicationBody {
		return nil, errors.New("incomplete or oversized anonymous publication response")
	}
	return data, nil
}

func TestReadAnonymousPublicationBodyRequiresCompleteBoundedBody(t *testing.T) {
	for _, size := range []int{maxAnonymousPublicationBody - 1, maxAnonymousPublicationBody, maxAnonymousPublicationBody + 1} {
		contents := bytes.Repeat([]byte{'x'}, size)
		got, err := readAnonymousPublicationBody(bytes.NewReader(contents))
		if size > maxAnonymousPublicationBody {
			if err == nil || got != nil {
				t.Fatal("oversized synthetic response did not fail closed")
			}
		} else if err != nil || !bytes.Equal(got, contents) {
			t.Fatalf("complete response of %d bytes was changed or rejected", size)
		}
	}
}
