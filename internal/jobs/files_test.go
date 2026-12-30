package jobs_test

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/retention"
)

type fileView struct {
	ID, Kind, Caption string
	JobID             string `json:"job_id"`
	QuestionID        string `json:"question_id"`
	MediaType         string `json:"media_type"`
	Width, Height     int
	Size              int64
	Data              []byte
}

const testPage = "<!doctype html><title>Look</title><p>Two looks</p>"

func testPicture(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, image.NewGray(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func (f *questionFixture) addFile(job string, data []byte) string {
	f.t.Helper()
	var out receipt
	decodeResponse(f.t, f.want(f.agent("POST", "/jobs/"+job+"/files", f.builder, map[string]any{"caption": "The new look", "data": data}), 201, ""), &out)
	return out.ID
}

func (f *questionFixture) files(job string) []fileView {
	f.t.Helper()
	r := f.request("GET", "/api/v1/projects/"+f.project+"/jobs/"+job)
	if plain := f.want(f.serve(r), 200, ""); strings.Contains(plain.Body.String(), `"files"`) {
		f.t.Fatal("a client that did not ask got files")
	}
	r = f.request("GET", "/api/v1/projects/"+f.project+"/jobs/"+job)
	r.Header.Set("X-FC-Job-Files", "1")
	var out struct{ Files []fileView }
	decodeResponse(f.t, f.want(f.serve(r), 200, ""), &out)
	return out.Files
}

// view loads a file the way a browser's own <img> or <iframe> does.
func (f *questionFixture) view(b browser, path, query string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "http://localhost/api/v1/projects/"+f.project+path+"/view?session="+b.id+query, nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	if change != nil {
		change(r)
	}
	return f.serve(r)
}

func TestFilesShowOnTheJobAndWithTheirQuestion(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.person(samLogin, "Sam")
	job := f.job(f.builder, "active")
	picture, page := testPicture(t), []byte(testPage)
	first, second := f.addFile(job, picture), f.addFile(job, page)
	ask := map[string]any{"question": "Which look?", "options": []string{"Go ahead", "Change it"}, "held_step": "Ship it", "files": []string{second}}
	question := f.ask(job, ask)
	// A file goes with one question.
	f.want(f.agent("POST", "/jobs/"+job+"/questions", f.builder, ask), 409, "file_unavailable")

	files := f.files(job)
	if len(files) != 2 || files[0].ID != first || files[0].Kind != "picture" || files[0].Width != 3 || files[0].Height != 2 || files[0].QuestionID != "" || files[0].Size != int64(len(picture)) ||
		files[1].Kind != "page" || files[1].QuestionID != question || files[1].Caption != "The new look" {
		t.Fatalf("files on the job: %+v", files)
	}
	var inbox struct{ Files []fileView }
	decodeResponse(t, f.want(f.browse(user, "GET", "/api/v1/projects/"+f.project+"/my-questions", nil), 200, ""), &inbox)
	if len(inbox.Files) != 1 || inbox.Files[0].ID != second {
		t.Fatalf("files in the inbox: %+v", inbox.Files)
	}
	var read fileView
	decodeResponse(t, f.want(f.serve(f.request("GET", "/api/v1/projects/"+f.project+"/jobs/"+job+"/files/"+first)), 200, ""), &read)
	if read.MediaType != "image/png" || !bytes.Equal(read.Data, picture) {
		t.Fatalf("an agent read %s, %d bytes", read.MediaType, len(read.Data))
	}

	path := "/jobs/" + job + "/files/"
	f.want(f.agent("DELETE", path+second, f.builder, map[string]any{}), 409, "file_in_question")
	f.want(f.answer(user, question, 1, "option", "Go ahead"), 200, "")
	f.want(f.agent("DELETE", path+second, f.builder, map[string]any{}), 200, "")
	f.want(f.agent("DELETE", path+second, f.builder, map[string]any{}), 404, "not_found")
	if files := f.files(job); len(files) != 1 || files[0].ID != first {
		t.Fatalf("after removal: %+v", files)
	}
}

func TestOnlyPeopleWhoSeeTheJobCanOpenItsFiles(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.person(samLogin, "Sam")
	job := f.job(f.builder, "active")
	picture := "/jobs/" + job + "/files/" + f.addFile(job, testPicture(t))
	page := "/jobs/" + job + "/files/" + f.addFile(job, []byte(testPage))

	shown := f.want(f.view(user, page, "", nil), 200, "")
	policy := shown.Header().Get("Content-Security-Policy")
	if shown.Body.String() != testPage || shown.Header().Get("Content-Type") != "text/html; charset=utf-8" || shown.Header().Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(policy, "sandbox; default-src 'none';") || strings.Contains(policy, "allow-") || strings.Contains(policy, "script") {
		t.Fatalf("page: %v", shown.Header())
	}
	if got := f.want(f.view(user, picture, "", nil), 200, ""); got.Header().Get("Content-Type") != "image/png" || got.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("picture: %v", got.Header())
	}

	// The address alone, another website and an agent's token open nothing.
	for name, r := range map[string]*httptest.ResponseRecorder{
		"no cookie":       f.view(browser{id: user.id}, page, "", nil),
		"another website": f.view(user, page, "", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }),
		"a token":         f.view(browser{}, page, "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+f.token) }),
		"signed out":      f.call("GET", "/api/v1/projects/"+f.project+picture, "", "", nil),
	} {
		if r.Code != 401 && r.Code != 403 && r.Code != 400 {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}

	other := f.createProject("elsewhere", "example/elsewhere")
	outsider := f.grant(other, "synthetic-outside-agent-token-12345", "read", "write")
	if r := f.call("GET", "/api/v1/projects/"+f.project+picture, outsider, "", nil); r.Code == 200 {
		t.Fatal("another project's agent read the file")
	}
	if r := f.call("GET", "/api/v1/projects/"+other+picture, outsider, "", nil); r.Code != 404 {
		t.Fatalf("the file showed in another project: %d", r.Code)
	}
	// The inbox lists other projects' questions, so their files open from here,
	// but only for someone who can change that project.
	fromOther := func(b browser) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://localhost/api/v1/projects/"+other+picture+"/view?session="+b.id+"&project="+f.project, nil)
		r.AddCookie(b.cookie)
		return f.serve(r)
	}
	f.want(fromOther(f.login(f.admin, other)), 200, "")
	f.want(fromOther(f.login(outsider, other)), 404, "not_found")

	// Only agents add and remove, and only with write access.
	f.want(f.browse(user, "POST", "/api/v1/projects/"+f.project+"/jobs/"+job+"/files", map[string]any{"caption": "Mine", "data": []byte(testPage)}), 403, "")
	reader := f.grant(f.project, "synthetic-reading-agent-token-12345", "read")
	f.want(f.callWorker("POST", "/api/v1/projects/"+f.project+"/jobs/"+job+"/files", reader, f.builder, "read-only", map[string]any{"caption": "Mine", "data": []byte(testPage)}), 403, "")
}

func TestFileLimitsAndCleanUp(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	path := "/jobs/" + job + "/files"
	add := func(caption string, data []byte) *httptest.ResponseRecorder {
		return f.agent("POST", path, f.builder, map[string]any{"caption": caption, "data": data})
	}
	picture := testPicture(t)
	largest := append([]byte("<!doctype html>"), bytes.Repeat([]byte(" "), 1536<<10-15)...)
	f.want(add("Largest", largest), 201, "")
	f.want(add("Too large", append(largest, ' ')), 400, "invalid_file")
	f.want(add("Empty", nil), 400, "invalid_file")
	f.want(add("Text", []byte("plain words")), 400, "invalid_file")
	f.want(add("Drawing", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)), 400, "invalid_file")
	f.want(add("Cut off", picture[:20]), 400, "invalid_file")
	f.want(add(" ", picture), 400, "validation_failed")
	f.want(add("Two\nlines", picture), 400, "validation_failed")
	for range 11 {
		f.want(add("One more", picture), 201, "")
	}
	f.want(add("Thirteenth", picture), 409, "too_many_files")

	next := f.job(f.builder, "active")
	if _, err := f.store.DB().Exec(`UPDATE job_files SET size=? WHERE job_id=? AND caption='Largest'`, 64<<20-11*len(picture)-10, job); err != nil {
		t.Fatal(err)
	}
	f.want(f.agent("POST", "/jobs/"+next+"/files", f.builder, map[string]any{"caption": "Full", "data": picture}), 409, "project_files_full")

	f.edit(job, f.builder, 200, "", map[string]any{"status": "completed", "result": map[string]any{"delivered": "Built"}, "what_changed": map[string]any{"size": "none"}})
	f.want(add("Late", picture), 409, "job_completed")
	if _, err := f.store.DB().Exec(`UPDATE job_files SET size=1536<<10 WHERE caption='Largest'`); err != nil {
		t.Fatal(err)
	}
	kept := f.addFile(next, picture)
	config := retention.Config{ReviewHistory: retention.DefaultHistory, JobHistory: retention.DefaultHistory, Receipts: retention.DefaultHistory, Diagnostics: retention.DefaultDiagnostics}
	count := func(job string) (n int) {
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM job_files WHERE job_id=?`, job).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, step := range []struct{ days, want int }{{29, 12}, {31, 0}} {
		old := time.Now().Add(-time.Duration(step.days) * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
		if _, err := f.store.DB().Exec(`UPDATE jobs SET updated_at=?`, old); err != nil {
			t.Fatal(err)
		}
		if _, skipped, err := retention.RunPass(t.Context(), f.store, config, time.Now()); err != nil || skipped {
			t.Fatal(skipped, err)
		}
		if got := count(job); got != step.want {
			t.Fatalf("%d days after finishing: %d files, want %d", step.days, got, step.want)
		}
	}
	if files := f.files(next); len(files) != 1 || files[0].ID != kept {
		t.Fatalf("an unfinished job lost its files: %+v", files)
	}
}

type timedOutUpload struct{}

func (timedOutUpload) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

func TestJobFileUploadTimeout(t *testing.T) {
	f := newQuestionFixture(t)
	job := f.job(f.builder, "active")
	r := f.request("POST", "/api/v1/projects/"+f.project+"/jobs/"+job+"/files")
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	r.Header.Set("X-FC-Worker", f.builder)
	r.Header.Set("Idempotency-Key", "slow")
	r.Header.Set("Content-Type", "application/json")
	r.Body = io.NopCloser(timedOutUpload{})
	r.ContentLength = -1
	f.want(f.serve(r), http.StatusRequestTimeout, "request_timeout")
	if len(f.files(job)) != 0 {
		t.Fatal("incomplete upload saved")
	}
}
