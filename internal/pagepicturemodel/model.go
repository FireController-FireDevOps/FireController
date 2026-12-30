// Package pagepicturemodel is the page picture contract shared by the service
// and its clients.
package pagepicturemodel

import (
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	CodeOff         = "page_pictures_off"
	CodeUnavailable = "page_pictures_unavailable"
	CodeUnprotected = "page_pictures_unprotected"
	CodeBusy        = "page_pictures_busy"
	CodeFailed      = "page_picture_failed"
	CodeNoPage      = "page_picture_no_page"
	CodeMoved       = "page_picture_moved"

	// WaitBudget is the longest a request waits for its turn, CaptureBudget
	// the longest one picture may take. RequestBudget covers both and transport.
	WaitBudget    = 25 * time.Second
	CaptureBudget = 45 * time.Second
	RequestBudget = 80 * time.Second

	MaxPageBytes   = 512
	MaxScrollBytes = 200

	MaxImageBytes = 2 << 20
	MaxTextBytes  = 64 << 10
	// MaxResponseBytes holds a base64 image and fully escaped page text.
	MaxResponseBytes = MaxImageBytes*4/3 + 6*MaxTextBytes + 16<<10
)

// Request names a page by its address below the project, as in the browser's
// address bar: "jobs/JOB_ID" or "settings?section=reviews". "delivery" is the
// project's first page. ScrollTo is a position in pixels, or words from the
// section to show.
type Request struct {
	Page     string `json:"page"`
	Size     string `json:"size,omitempty"`
	ScrollTo string `json:"scroll_to,omitempty"`
}

type Picture struct {
	Path string `json:"path"`
	Size string `json:"size"`
	// State is ready, or still_loading when the page never settled.
	State      string `json:"state"`
	PageHeight int    `json:"page_height"`
	// ScrolledTo is how far down the page the picture starts, in pixels.
	ScrolledTo int `json:"scrolled_to"`
	// SectionFound is false when ScrollTo's words are not on the page; the
	// picture then shows its top.
	SectionFound bool `json:"section_found"`
	// CutOff says more of the page continues below the picture.
	CutOff         bool     `json:"cut_off"`
	FailedRequests []string `json:"failed_requests"`
	Text           string   `json:"text"`
	// Image is a base64 PNG: strict response decoding has no byte fields.
	Image string `json:"image"`
}

func Sizes() []string { return []string{"desktop", "phone"} }

var (
	identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	below    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}(?:/[A-Za-z0-9_-]{1,128})*$`)
	anchor   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// Path builds the page's address on this site, or reports an invalid request.
// The project is always the caller's own, so no request can leave it.
func (r Request) Path(project string) (string, bool) {
	if r.Size != "desktop" && r.Size != "phone" || !identity.MatchString(project) || len(r.Page) > MaxPageBytes ||
		len(r.ScrollTo) > MaxScrollBytes || !utf8.ValidString(r.ScrollTo) || r.ScrollTo != strings.TrimSpace(r.ScrollTo) {
		return "", false
	}
	rest, fragment, hasFragment := strings.Cut(r.Page, "#")
	page, search, hasSearch := strings.Cut(rest, "?")
	if !below.MatchString(page) || hasFragment && !anchor.MatchString(fragment) {
		return "", false
	}
	path := "/projects/" + project
	if page != "delivery" {
		path += "/" + page
	}
	if hasSearch {
		// Encoding again leaves only characters that cannot change the address.
		values, err := url.ParseQuery(search)
		if err != nil || len(values) == 0 {
			return "", false
		}
		path += "?" + values.Encode()
	}
	if hasFragment {
		path += "#" + fragment
	}
	return path, true
}
