package mcpadapter_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

// Every argument the question tools advertise reaches the real service, and
// the CLI asks the same way.
func TestJobQuestionToolsReachTheService(t *testing.T) {
	f := mutationFixture(t)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	binding := localContext()
	binding.ServerURL, binding.InstanceID, binding.ProjectID, binding.WorkerID = service.URL, f.store.InstanceID(), f.project, f.sender
	path := profiles(t, map[string]profile.Context{"chosen": binding}, f.credential)
	session := connect(t, adapter(t, path, "chosen"), "")
	var job client.JobReceipt
	decodeResult(t, call(t, session, "jobs_create", map[string]any{"idempotency_key": "setup", "title": "Job", "brief": "Brief", "status": "active"}), &job)

	step := map[string]any{"job_id": job.ID, "idempotency_key": "step", "question": "Which colour?", "detail": "Both are ready.",
		"options": []string{"Red", "Blue"}, "recommended": "Blue", "held_step": "Paint the door", "for_user": "Sam", "files": []string{""}}
	whole := map[string]any{"job_id": job.ID, "idempotency_key": "whole", "question": "Carry on at all?", "whole_job": true}
	settle := map[string]any{"job_id": job.ID, "question_id": "", "idempotency_key": "settle", "expected_revision": 1, "action": "withdraw", "text": "Found out."}
	move := map[string]any{"job_id": job.ID, "question_id": "", "idempotency_key": "move", "expected_revision": 1, "action": "send_to", "for_user": "Sam"}
	sent := map[string][]string{
		"job_question_ask":    slices.Sorted(maps.Keys(mergedArguments(step, whole))),
		"job_question_update": slices.Sorted(maps.Keys(mergedArguments(settle, move))),
	}
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if want, ok := sent[tool.Name]; ok {
			if have := slices.Sorted(maps.Keys(tool.InputSchema.(map[string]any)["properties"].(map[string]any))); !slices.Equal(have, want) {
				t.Fatalf("%s advertises %v, this test sends %v", tool.Name, have, want)
			}
			delete(sent, tool.Name)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("tools not listed: %v", sent)
	}

	// The page goes on the job first, then with the question, and reads back.
	page := "<!doctype html><title>Colours</title>"
	add := map[string]any{"job_id": job.ID, "idempotency_key": "page", "caption": "Both colours", "html": page}
	var added, picture client.JobFileReceipt
	decodeResult(t, call(t, session, "job_file_add", add), &added)
	add["image_base64"] = "AAAA"
	errorResult(t, call(t, session, "job_file_add", add), "invalid_arguments")
	delete(add, "html")
	add["idempotency_key"] = "bad-picture"
	errorResult(t, call(t, session, "job_file_add", add), "invalid_file")
	dot := filepath.Join(t.TempDir(), "dot.png")
	pixels, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")
	if err := os.WriteFile(dot, pixels, 0o644); err != nil {
		t.Fatal(err)
	}
	runCLI := func(into any, args ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		if code := cli.Run(append([]string{"--profiles-file", path, "--profile", "chosen", "jobs"}, args...), nil, &out, &stderr); code != cli.ExitSuccess || json.Unmarshal(out.Bytes(), into) != nil {
			t.Fatalf("CLI %v: %d %s %s", args, code, &out, &stderr)
		}
	}
	runCLI(&picture, "file-add", job.ID, "--file", dot, "--caption", "A dot", "--key", "dot")
	readFile := func(id string) *mcp.CallToolResult {
		t.Helper()
		read, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "job_file_read", Arguments: map[string]any{"job_id": job.ID, "file_id": id}})
		if err != nil || len(read.Content) == 0 {
			t.Fatal(read, err)
		}
		return read
	}
	shown := readFile(picture.ID)
	if image, ok := shown.Content[len(shown.Content)-1].(*mcp.ImageContent); shown.IsError || !ok || !bytes.Equal(image.Data, pixels) || image.MIMEType != "image/png" {
		t.Fatalf("picture result: %+v", shown)
	}
	shown = readFile(added.ID)
	if text, ok := shown.Content[len(shown.Content)-1].(*mcp.TextContent); shown.IsError || !ok || text.Text != page {
		t.Fatalf("page result: %+v", shown)
	}
	var saved map[string]any
	runCLI(&saved, "file-read", job.ID, picture.ID, "--out", dot+".copy")
	if copied, err := os.ReadFile(dot + ".copy"); err != nil || !bytes.Equal(copied, pixels) {
		t.Fatalf("saved picture: %v", err)
	}
	var out0, err0 bytes.Buffer
	if code := cli.Run([]string{"--profiles-file", path, "--profile", "chosen", "jobs", "file-read", job.ID, picture.ID, "--out", dot}, nil, &out0, &err0); code == cli.ExitSuccess {
		t.Fatal("an existing file was replaced")
	}
	step["files"] = []string{added.ID}

	errorResult(t, call(t, session, "job_question_ask", step), "person_not_on_project")
	const at = "2026-12-23T00:00:00Z"
	for _, statement := range []string{
		`INSERT INTO users(id,name,created_at,actor_id) VALUES('user_sam','Sam','` + at + `','principal_test')`,
		`INSERT INTO user_logins(principal_id,user_id,linked_at) SELECT principal_id,'user_sam','` + at + `' FROM credentials LIMIT 1`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	var first, second, settled client.JobQuestionReceipt
	decodeResult(t, call(t, session, "job_question_ask", step), &first)
	decodeResult(t, call(t, session, "job_question_ask", whole), &second)
	move["question_id"] = second.ID
	decodeResult(t, call(t, session, "job_question_update", move), &settled)
	settle["question_id"], settle["expected_revision"] = second.ID, 2
	decodeResult(t, call(t, session, "job_question_update", settle), &settled)
	if first.State != "open" || second.State != "open" || settled.State != "withdrawn" || settled.Revision != 3 {
		t.Fatalf("receipts: %+v %+v %+v", first, second, settled)
	}
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--profiles-file", path, "--profile", "chosen", "jobs", "ask", job.ID, "--question", "Which handle?", "--attach", picture.ID, "--held-step", "Fit the handle", "--key", "cli"}, nil, &out, &stderr)
	var fromCLI client.JobQuestionReceipt
	if code != cli.ExitSuccess || json.Unmarshal(out.Bytes(), &fromCLI) != nil || fromCLI.State != "open" {
		t.Fatalf("CLI ask: %d %s %s", code, &out, &stderr)
	}
	var read client.Job
	decodeResult(t, call(t, session, "job_read", map[string]any{"job_id": job.ID}), &read)
	if len(read.Files) != 2 || read.Files[0].QuestionID != first.ID || read.Files[1].QuestionID != fromCLI.ID {
		t.Fatalf("files on the job: %+v", read.Files)
	}
	errorResult(t, call(t, session, "job_file_remove", map[string]any{"job_id": job.ID, "file_id": added.ID, "idempotency_key": "early"}), "file_in_question")
	runCLI(&settled, "question", job.ID, fromCLI.ID, "--expect-revision", "1", "--withdraw", "Found out.", "--key", "cli-withdraw")
	var removed client.JobFileReceipt
	runCLI(&removed, "file-remove", job.ID, picture.ID, "--key", "remove")
	if removed.Outcome != "removed" {
		t.Fatalf("removal: %+v", removed)
	}
	index := slices.IndexFunc(read.Questions, func(q client.JobQuestion) bool { return q.ID == first.ID })
	if len(read.Questions) != 3 || index < 0 {
		t.Fatalf("questions on the job: %+v", read.Questions)
	}
	if q := read.Questions[index]; q.Question != "Which colour?" || q.Detail != "Both are ready." || !slices.Equal(q.Options, []string{"Red", "Blue"}) || q.Recommended != "Blue" || q.HeldStep != "Paint the door" || q.UserName != "Sam" {
		t.Fatalf("question lost what was asked: %+v", q)
	}
}

func mergedArguments(sets ...map[string]any) map[string]any {
	all := map[string]any{}
	for _, set := range sets {
		maps.Copy(all, set)
	}
	return all
}

// Fill a PNG comment to reach the exact byte limit without a large bitmap.
func fullSizePicture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 10, 10))); err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("x"), client.MaxJobFileBytes-buf.Len())
	binary.BigEndian.PutUint32(chunk, uint32(len(chunk)-12))
	copy(chunk[4:], "tEXtComment\x00")
	binary.BigEndian.PutUint32(chunk[len(chunk)-4:], crc32.ChecksumIEEE(chunk[4:len(chunk)-4]))
	// Insert after the signature and IHDR.
	data := append(append(bytes.Clone(buf.Bytes()[:33]), chunk...), buf.Bytes()[33:]...)
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestJobFileUploadAtLimit(t *testing.T) {
	f, service, _, _, _ := connectorFixture(t)
	token := core.NewID("synthetic")
	connectorGrant(t, f, token, f.sender, "grant", []string{"read", "write"}, 200)
	session := connectorSDK(t, service, token, "2025-11-25")
	var job client.JobReceipt
	decodeResult(t, call(t, session, "jobs_create", map[string]any{"title": "Files", "brief": "Test files", "status": "active", "idempotency_key": "setup"}), &job)
	data := fullSizePicture(t)
	args := map[string]any{"job_id": job.ID, "caption": "One picture", "image_base64": base64.StdEncoding.EncodeToString(data), "idempotency_key": "photo", "as_worker": f.sender}
	var receipt client.JobFileReceipt
	decodeResult(t, call(t, session, "job_file_add", args), &receipt)
	if receipt.Outcome != "added" || receipt.ID == "" {
		t.Fatal(receipt)
	}

	// Replay through the CLI with the same bytes, worker, caption and key.
	binding := localContext()
	binding.ServerURL, binding.InstanceID, binding.ProjectID, binding.WorkerID = service.URL, f.store.InstanceID(), f.project, f.sender
	credential := filepath.Join(t.TempDir(), "connector.token")
	if err := os.WriteFile(credential, []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := profiles(t, map[string]profile.Context{"chosen": binding}, credential)
	file := filepath.Join(t.TempDir(), "large.png")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	var replay client.JobFileReceipt
	if code := cli.Run([]string{"--profiles-file", path, "--profile", "chosen", "jobs", "file-add", job.ID, "--file", file, "--caption", "One picture", "--key", "photo"}, nil, &stdout, &stderr); code != cli.ExitSuccess || json.Unmarshal(stdout.Bytes(), &replay) != nil || replay != receipt {
		t.Fatal(code, replay, stderr.String())
	}

	args["image_base64"] = base64.StdEncoding.EncodeToString(append(data, 0))
	args["idempotency_key"] = "too-large"
	errorResult(t, call(t, session, "job_file_add", args), "invalid_arguments")
}
