package jobs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // Reads the size of a JPEG picture.
	_ "image/png"  // Reads the size of a PNG picture.
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A job file is a picture or a web page an agent puts on a job, or on a question
// it asks there, for people to look at. See docs/job-files.md.
const (
	filePicture = "picture"
	filePage    = "page"

	maxFileBytes        = 1536 << 10
	maxFileCaptionBytes = 300
	maxJobFiles         = 12
	maxProjectFileBytes = 64 << 20
	maxPictureSide      = 20000

	fileEvent = "job.file_changed"
)

// jobFilesHeader asks for files on a job read. Older clients refuse fields they
// don't know, so they are only sent when asked for.
const jobFilesHeader = "X-FC-Job-Files"

func wantsJobFiles(r *http.Request) bool { return r.Header.Get(jobFilesHeader) == "1" }

func registerFiles(mux apiroutes.Registrar, store *core.Store) {
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/jobs/{job_id}/files", addFile(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}", readFile(store))
	apiroutes.Client(mux).HandleFunc("DELETE /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}", removeFile(store))
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/jobs/{job_id}/files/{file_id}/view", viewFile(store))
}

type jobFile struct {
	ID    string `json:"id"`
	JobID string `json:"job_id"`
	// QuestionID is the question it was asked with. Empty is the job itself.
	QuestionID string `json:"question_id"`
	Kind       string `json:"kind"`
	Caption    string `json:"caption"`
	// Width and Height are a picture's pixels, and 0 for a page.
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"created_at"`
}

// jobFileBody is a file with its contents, which JSON carries as base64.
type jobFileBody struct {
	jobFile
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"`
}

type fileReceipt struct {
	ID      string `json:"id"`
	JobID   string `json:"job_id"`
	Outcome string `json:"outcome"`
}

const fileColumns = `id,job_id,coalesce(question_id,''),kind,caption,width,height,size,created_at`

func scanFile(row interface{ Scan(...any) error }, extra ...any) (jobFile, error) {
	var f jobFile
	err := row.Scan(append([]any{&f.ID, &f.JobID, &f.QuestionID, &f.Kind, &f.Caption, &f.Width, &f.Height, &f.Size, &f.CreatedAt}, extra...)...)
	return f, err
}

func listFiles(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]jobFile, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+fileColumns+` FROM job_files WHERE `+where+` ORDER BY created_at,id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []jobFile{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func readJobFiles(ctx context.Context, tx *sql.Tx, project, job string) (*[]jobFile, error) {
	files, err := listFiles(ctx, tx, `project_id=? AND job_id=?`, project, job)
	return &files, err
}

// readQuestionFiles returns the files of the questions in a person's inbox.
func readQuestionFiles(ctx context.Context, tx *sql.Tx, lists ...[]myQuestion) ([]jobFile, error) {
	out := []jobFile{}
	seen := map[[2]string]bool{}
	for _, list := range lists {
		for _, q := range list {
			// The primary key finds a job's files, so each job is read once.
			key := [2]string{q.ProjectID, q.JobID}
			if seen[key] {
				continue
			}
			seen[key] = true
			files, err := listFiles(ctx, tx, `project_id=? AND job_id=? AND question_id IS NOT NULL`, q.ProjectID, q.JobID)
			if err != nil {
				return nil, err
			}
			out = append(out, files...)
		}
	}
	return out, nil
}

type addFileRequest struct {
	Caption string `json:"caption"`
	// Data is base64.
	Data string `json:"data"`
}

func invalidFile(message string) error {
	return core.Fail("invalid_file", message, http.StatusBadRequest)
}

// inspectFile decides what a file is from its contents, never from a name.
func inspectFile(data []byte) (jobFile, string, error) {
	if len(data) == 0 || len(data) > maxFileBytes {
		return jobFile{}, "", invalidFile(fmt.Sprintf("A file holds 1 byte to %d KiB. Crop a larger picture or save it as JPEG.", maxFileBytes>>10))
	}
	media, _, _ := strings.Cut(http.DetectContentType(data), ";")
	file := jobFile{Kind: filePicture, Size: int64(len(data))}
	switch media {
	case "image/png", "image/jpeg":
		config, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || config.Width < 1 || config.Height < 1 || config.Width > maxPictureSide || config.Height > maxPictureSide {
			return jobFile{}, "", invalidFile("The picture can't be read, or a side is longer than 20000 pixels.")
		}
		file.Width, file.Height = config.Width, config.Height
	case "text/html":
		if !utf8.Valid(data) {
			return jobFile{}, "", invalidFile("Save the page as UTF-8.")
		}
		file.Kind = filePage
	default:
		return jobFile{}, "", invalidFile("Use a PNG or JPEG picture, or one HTML page that starts with <!doctype html>.")
	}
	return file, media, nil
}

func addFile(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		if err == nil {
			err = requireAgent(scope)
		}
		var req addFileRequest
		if err == nil {
			// base64 takes four bytes for three.
			err = core.ReadJSONLimit(w, r, &req, maxFileBytes*4/3+4<<10)
		}
		var key string
		if err == nil {
			key, err = core.IdempotencyKey(r, "idempotency_key_required")
		}
		var file jobFile
		var media string
		var body []byte
		if err == nil {
			req.Caption = strings.TrimSpace(req.Caption)
			if !validCheckpointText(req.Caption, maxFileCaptionBytes, true) || strings.ContainsAny(req.Caption, "\r\n") {
				err = core.Fail("validation_failed", "Say what the file shows in caption: one line of at most 300 bytes.", http.StatusBadRequest)
			} else if body, err = base64.StdEncoding.Strict().DecodeString(req.Data); err != nil {
				err = invalidFile("Send the file as base64 in data.")
			} else {
				file, media, err = inspectFile(body)
			}
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		jobID := r.PathValue("job_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "jobs.file_add", Target: jobID, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
				return nil, err
			}
			j, err := readJob(ctx, tx, scope.ProjectID, jobID)
			if err != nil {
				return nil, err
			}
			if j.Status == "completed" {
				return nil, core.Fail("job_completed", "Reopen the job before adding a file to it.", http.StatusConflict)
			}
			var count, used int64
			if err := tx.QueryRowContext(ctx, `SELECT coalesce(sum(job_id=?2),0),coalesce(sum(size),0) FROM job_files WHERE project_id=?1`, scope.ProjectID, jobID).Scan(&count, &used); err != nil {
				return nil, err
			}
			if count >= maxJobFiles {
				return nil, core.Fail("too_many_files", "This job already has twelve files. Remove one nobody needs first.", http.StatusConflict)
			}
			if used+file.Size > maxProjectFileBytes {
				return nil, core.Fail("project_files_full", "This project's files already take 64 MiB. Remove some nobody needs from its jobs first.", http.StatusConflict)
			}
			id := core.NewID("file")
			if _, err := tx.ExecContext(ctx, `INSERT INTO job_files(project_id,job_id,id,worker_id,actor_id,kind,media_type,caption,width,height,size,created_at,body) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				scope.ProjectID, jobID, id, scope.WorkerID, scope.PrincipalID, file.Kind, media, req.Caption, file.Width, file.Height, file.Size, timestamp(), body); err != nil {
				return nil, err
			}
			return fileReceipt{ID: id, JobID: jobID, Outcome: "added"}, core.AppendEvent(ctx, tx, scope, fileEvent, jobID, j.Revision, struct{}{})
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusCreated, json.RawMessage(result))
	}
}

func fileNotFound() error {
	return core.Fail("not_found", "The file was not found on this job.", http.StatusNotFound)
}

func readFileBody(ctx context.Context, tx *sql.Tx, project, job, id string) (jobFileBody, error) {
	var out jobFileBody
	var err error
	out.jobFile, err = scanFile(tx.QueryRowContext(ctx, `SELECT `+fileColumns+`,media_type,body FROM job_files WHERE project_id=? AND job_id=? AND id=?`, project, job, id), &out.MediaType, &out.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return out, fileNotFound()
	}
	return out, err
}

func readFile(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		var out jobFileBody
		if err == nil {
			err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
				var err error
				out, err = readFileBody(ctx, tx, scope.ProjectID, r.PathValue("job_id"), r.PathValue("file_id"))
				return err
			})
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}

// removeFile takes a file off a job. One that a person is being asked about
// stays until the question is settled, so nobody answers about something gone.
func removeFile(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		if err == nil {
			err = requireAgent(scope)
		}
		var key string
		if err == nil {
			key, err = core.IdempotencyKey(r, "idempotency_key_required")
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		jobID, id := r.PathValue("job_id"), r.PathValue("file_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "jobs.file_remove", Target: id, Key: key, Request: jobID}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
				return nil, err
			}
			j, err := readJob(ctx, tx, scope.ProjectID, jobID)
			if err != nil {
				return nil, err
			}
			var state string
			err = tx.QueryRowContext(ctx, `SELECT coalesce(q.state,'') FROM job_files f LEFT JOIN job_questions q ON q.project_id=f.project_id AND q.id=f.question_id WHERE f.project_id=? AND f.job_id=? AND f.id=?`,
				scope.ProjectID, jobID, id).Scan(&state)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fileNotFound()
			}
			if err != nil {
				return nil, err
			}
			if state == questionOpen || state == questionReplied {
				return nil, core.Fail("file_in_question", "This file belongs to a question that is not settled. Settle or withdraw the question first.", http.StatusConflict)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM job_files WHERE project_id=? AND job_id=? AND id=?`, scope.ProjectID, jobID, id); err != nil {
				return nil, err
			}
			return fileReceipt{ID: id, JobID: jobID, Outcome: "removed"}, core.AppendEvent(ctx, tx, scope, fileEvent, jobID, j.Revision, struct{}{})
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}

// attachFiles moves files already on the job to the question asked about them.
func attachFiles(ctx context.Context, tx *sql.Tx, project, job, question string, files []string) error {
	for _, id := range files {
		result, err := tx.ExecContext(ctx, `UPDATE job_files SET question_id=? WHERE project_id=? AND job_id=? AND id=? AND question_id IS NULL`, question, project, job, id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, core.Fail("file_unavailable", "File "+id+" is not on this job, or belongs to another question. Add it to this job again.", http.StatusConflict))
		}
	}
	return nil
}

func validFileIDs(ids []string) bool {
	seen := []string{}
	for _, id := range ids {
		if id == "" || len(id) > 128 || slices.Contains(seen, id) {
			return false
		}
		seen = append(seen, id)
	}
	return len(ids) <= maxJobFiles
}

// The page is an agent's own HTML. The sandbox gives it no origin, scripts,
// forms or cookies, and it can load nothing: pictures and fonts must be in it.
const pagePolicy = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"

// viewFile is what the website's own <img> and <iframe> load. Those can't send
// headers, so the address names the browser session; the session's HttpOnly
// cookie is what signs in, and the address alone opens nothing. project selects
// another project's file, for a question in the person's inbox.
func viewFile(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, err := core.QueryKeys(r, "invalid_query", "session", "project")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" || len(r.Header.Values("Authorization")) != 0 {
			core.WriteError(w, core.Fail("forbidden", "Only this website can show a job's file.", http.StatusForbidden))
			return
		}
		r.Header.Set("X-FC-Browser-Session", query.Get("session"))
		r.Header.Set("X-FC-Instance", store.InstanceID())
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		project := query.Get("project")
		var out jobFileBody
		read := func(ctx context.Context, tx *sql.Tx) error {
			var err error
			out, err = readFileBody(ctx, tx, project, r.PathValue("job_id"), r.PathValue("file_id"))
			return err
		}
		if project == "" || project == scope.ProjectID {
			project = scope.ProjectID
			err = store.Read(r.Context(), scope, read)
		} else {
			err = store.ReadBrowserWritableProjects(r, func(ctx context.Context, tx *sql.Tx, projects []string) error {
				if !slices.Contains(projects, project) {
					return fileNotFound()
				}
				return read(ctx, tx)
			})
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		header := w.Header()
		header.Set("Content-Type", out.MediaType)
		if out.Kind == filePage {
			header.Set("Content-Type", "text/html; charset=utf-8")
		}
		header.Set("Content-Length", strconv.Itoa(len(out.Data)))
		header.Set("Content-Security-Policy", pagePolicy)
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "SAMEORIGIN")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		// A shared computer must not keep it after the person signs out.
		header.Set("Cache-Control", "no-store")
		_, _ = w.Write(out.Data)
	}
}
