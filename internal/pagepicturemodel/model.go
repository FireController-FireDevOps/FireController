// Package pagepicturemodel is the page picture contract shared by the service
// and its clients.
package pagepicturemodel

import (
	"net/url"
	"regexp"
	"strconv"
	"time"
)

const (
	CodeOff         = "page_pictures_off"
	CodeUnavailable = "page_pictures_unavailable"
	CodeBusy        = "page_pictures_busy"
	CodeFailed      = "page_picture_failed"

	// WaitBudget is the longest a request waits for its turn, CaptureBudget
	// the longest one picture may take. RequestBudget covers both and transport.
	WaitBudget    = 25 * time.Second
	CaptureBudget = 35 * time.Second
	RequestBudget = 70 * time.Second

	MaxImageBytes = 2 << 20
	MaxTextBytes  = 64 << 10
	// MaxResponseBytes holds a base64 image and fully escaped page text.
	MaxResponseBytes = MaxImageBytes*4/3 + 6*MaxTextBytes + 16<<10
)

// Request names a page by kind, never by address. ID selects the job, note,
// worker, conversation, pull request or run of the kinds that show one.
type Request struct {
	Page string `json:"page"`
	ID   string `json:"id,omitempty"`
	Size string `json:"size,omitempty"`
}

type Picture struct {
	Path string `json:"path"`
	Size string `json:"size"`
	// State is ready, or still_loading when the page never settled.
	State      string `json:"state"`
	PageHeight int    `json:"page_height"`
	// CutOff says more of the page continues below the picture.
	CutOff         bool     `json:"cut_off"`
	FailedRequests []string `json:"failed_requests"`
	Text           string   `json:"text"`
	// Image is a base64 PNG: strict response decoding has no byte fields.
	Image string `json:"image"`
}

// pages maps each kind to its path below the project; a trailing slash takes an ID.
var pages = map[string]string{
	"delivery": "", "project": "/project", "jobs": "/jobs", "job": "/jobs/", "changes": "/changes",
	"health": "/health", "workers": "/workers", "worker": "/workers/", "notes": "/notes", "note": "/notes/",
	"inbox": "/inbox", "conversation": "/inbox/", "reviews": "/reviews", "review_history": "/reviews/history",
	"pull_request": "/reviews/pulls/", "review_run": "/reviews/runs/",
}

// Pages lists the page kinds in display order.
func Pages() []string {
	return []string{"delivery", "project", "jobs", "job", "changes", "health", "workers", "worker", "notes", "note", "inbox", "conversation", "reviews", "review_history", "pull_request", "review_run"}
}

func Sizes() []string { return []string{"desktop", "phone"} }

var identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Path builds the page's address below the site, or reports an invalid request.
func (r Request) Path(project string) (string, bool) {
	below, ok := pages[r.Page]
	if !ok || r.Size != "desktop" && r.Size != "phone" || !identity.MatchString(project) {
		return "", false
	}
	if takesID := below != "" && below[len(below)-1] == '/'; takesID != (r.ID != "") {
		return "", false
	}
	if r.ID != "" && !identity.MatchString(r.ID) {
		return "", false
	}
	if r.Page == "pull_request" {
		if n, err := strconv.ParseInt(r.ID, 10, 32); err != nil || n < 1 || strconv.FormatInt(n, 10) != r.ID {
			return "", false
		}
	}
	return "/projects/" + url.PathEscape(project) + below + r.ID, true
}
