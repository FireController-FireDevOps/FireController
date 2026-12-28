package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

// MaxJobFileBytes is the largest picture or page a job takes.
const MaxJobFileBytes = 1536 << 10

const jobFileBudget = 30 * time.Second

// JobFile is a picture or web page an agent put on a job for people to look at.
type JobFile struct {
	ID    string `json:"id"`
	JobID string `json:"job_id"`
	// QuestionID is the question it was asked with. Empty is the job itself.
	QuestionID string `json:"question_id"`
	Kind       string `json:"kind"`
	Caption    string `json:"caption"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Size       int64  `json:"size"`
	CreatedAt  string `json:"created_at"`
}

// JobFileBody is a file with its contents as base64.
type JobFileBody struct {
	ID         string `json:"id"`
	JobID      string `json:"job_id"`
	QuestionID string `json:"question_id"`
	Kind       string `json:"kind"`
	Caption    string `json:"caption"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Size       int64  `json:"size"`
	CreatedAt  string `json:"created_at"`
	MediaType  string `json:"media_type"`
	Data       string `json:"data"`
}

// File is the same file without its contents.
func (b JobFileBody) File() JobFile {
	return JobFile{ID: b.ID, JobID: b.JobID, QuestionID: b.QuestionID, Kind: b.Kind, Caption: b.Caption, Width: b.Width, Height: b.Height, Size: b.Size, CreatedAt: b.CreatedAt}
}

// AddJobFileRequest holds the file as base64. The service works out what it is.
type AddJobFileRequest struct {
	Caption string `json:"caption"`
	Data    string `json:"data"`
}

type JobFileReceipt struct {
	ID      string `json:"id"`
	JobID   string `json:"job_id"`
	Outcome string `json:"outcome"`
}

// ValidateAddJobFile checks the bounds. The service explains any other refusal.
func ValidateAddJobFile(in AddJobFileRequest) error {
	if !checkpointText(in.Caption, 300, true) || strings.ContainsAny(in.Caption, "\r\n") || in.Data == "" || len(in.Data) > base64.StdEncoding.EncodedLen(MaxJobFileBytes) {
		return mutationValidation()
	}
	return nil
}

func (c *Client) AddJobFile(ctx context.Context, key, jobID string, in AddJobFileRequest) (JobFileReceipt, error) {
	if !validMutationKey(key) || !validID(jobID) || c.identity.WorkerID == "" {
		return JobFileReceipt{}, mutationValidation()
	}
	if err := ValidateAddJobFile(in); err != nil {
		return JobFileReceipt{}, err
	}
	var out JobFileReceipt
	body, err := json.Marshal(in)
	if err != nil {
		return JobFileReceipt{}, mutationValidation()
	}
	if err := c.requestWithTimeout(ctx, http.MethodPost, c.projectPath("jobs", jobID, "files"), nil, true, key, body, http.StatusCreated, true, &out, maxResponseBytes, decodeResponse, nil, jobFileBudget); err != nil {
		return JobFileReceipt{}, err
	}
	if !validID(out.ID) || out.JobID != jobID || out.Outcome != "added" {
		return JobFileReceipt{}, unknownMutation("invalid_response", "The service returned an invalid file receipt; its outcome is unknown.", http.StatusCreated)
	}
	return out, nil
}

func (c *Client) RemoveJobFile(ctx context.Context, key, jobID, fileID string) (JobFileReceipt, error) {
	if !validMutationKey(key) || !validID(jobID) || !validID(fileID) || c.identity.WorkerID == "" {
		return JobFileReceipt{}, mutationValidation()
	}
	var out JobFileReceipt
	if err := c.mutate(ctx, http.MethodDelete, c.projectPath("jobs", jobID, "files", fileID), key, struct{}{}, http.StatusOK, &out); err != nil {
		return JobFileReceipt{}, err
	}
	if out.ID != fileID || out.JobID != jobID || out.Outcome != "removed" {
		return JobFileReceipt{}, unknownMutation("invalid_response", "The service returned an invalid file receipt; its outcome is unknown.", http.StatusOK)
	}
	return out, nil
}

// JobFile reads one file with its contents.
func (c *Client) JobFile(ctx context.Context, jobID, fileID string) (JobFileBody, []byte, error) {
	if !validID(jobID) || !validID(fileID) {
		return JobFileBody{}, nil, validation()
	}
	var out JobFileBody
	if err := c.requestWithTimeout(ctx, http.MethodGet, c.projectPath("jobs", jobID, "files", fileID), nil, true, "", nil, http.StatusOK, false, &out, maxResponseBytes, decodeResponse, nil, jobFileBudget); err != nil {
		return JobFileBody{}, nil, err
	}
	data, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil || int64(len(data)) != out.Size || out.ID != fileID || !validJobFiles(jobID, []JobFile{out.File()}) {
		return JobFileBody{}, nil, invalidResponse()
	}
	return out, data, nil
}

// An older service sends no files.
func validJobFiles(job string, files []JobFile) bool {
	seen := map[string]bool{}
	for _, f := range files {
		if !validID(f.ID) || seen[f.ID] || f.JobID != job || f.QuestionID != "" && !validID(f.QuestionID) || !slices.Contains([]string{"picture", "page"}, f.Kind) ||
			!checkpointText(f.Caption, 300, true) || f.Width < 0 || f.Height < 0 || f.Size < 1 || !validJobProgressTime(f.CreatedAt) {
			return false
		}
		seen[f.ID] = true
	}
	return true
}

func validFileIDs(ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return len(ids) <= 12
}
