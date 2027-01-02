package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

var browserRoleName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

var browserHealthIssueID = regexp.MustCompile(`^health_issue_[0-9a-f]{32}$`)

// BrowserSessionOrigin checks the actual serving origin, without trusting
// forwarding headers. Connection/logout allow non-browser clients to omit
// Origin; cookie-authenticated domain mutations require it.
func BrowserSessionOrigin(r *http.Request, required bool) error {
	bad := Fail("forbidden", "Browser session requests must use the same origin.", 403)
	sites := r.Header.Values("Sec-Fetch-Site")
	if len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin" && sites[0] != "same-site" && sites[0] != "none" {
		return bad
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 && !required {
		return nil
	}
	if len(origins) != 1 {
		return bad
	}
	origin, err := url.Parse(origins[0])
	scheme := "https"
	if BrowserSessionLocalHTTP(r) {
		scheme = "http"
	}
	if err != nil || strings.ContainsAny(origins[0], "?#") || origin.Scheme != scheme || !strings.EqualFold(origin.Host, r.Host) || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" || origin.Opaque != "" || origin.ForceQuery {
		return bad
	}
	return nil
}

// browserMutationAllowed is deliberately an allowlist independent of original
// credential authority. Newly registered handlers do not gain cookie access.
func browserMutationAllowed(r *http.Request, project string) bool {
	base := "/api/v1/projects/" + project + "/"
	if r.Method == http.MethodPut {
		if r.URL.Path == base+"presentation" || r.URL.Path == base+"work-style" || browserRoleChange(r, project) {
			return true
		}
		// Any shared project-scope setting; its handler checks the authority
		// the descriptor names. Worker-specific settings stay off cookies.
		key, found := strings.CutPrefix(r.URL.Path, base+"settings/")
		desc, known := settingsmodel.Lookup(key)
		return found && known && desc.WorkerID == "" && desc.ValidScope("project")
	}
	if r.Method != http.MethodPost {
		return false
	}
	if r.URL.Path == base+"messages" || r.URL.Path == base+"page-questions" || r.URL.Path == base+"page-questions/read" || r.URL.Path == base+"my-profile" {
		return true
	}
	if r.URL.Path == base+"reviews/queue-priority" {
		return true
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, base), "/")
	if strings.HasPrefix(r.URL.Path, base) && len(parts) == 4 && parts[0] == "health" && parts[1] == "issues" && parts[3] == "resolve" {
		return browserHealthIssueID.MatchString(parts[2])
	}
	if strings.HasPrefix(r.URL.Path, base) && len(parts) == 4 && parts[0] == "reviews" && parts[1] == "pulls" && (parts[3] == "scheduling" || parts[3] == "merge") {
		pull, err := strconv.ParseInt(parts[2], 10, 32)
		return err == nil && pull > 0 && strconv.FormatInt(pull, 10) == parts[2]
	}
	// Per-PR Hosted/CLI round controls (grant, close, taper) from the queue card.
	if strings.HasPrefix(r.URL.Path, base) && len(parts) == 4 && parts[0] == "reviews" && parts[1] == "rounds" && (parts[3] == "hosted" || parts[3] == "cli") {
		pull, err := strconv.ParseInt(parts[2], 10, 32)
		return err == nil && pull > 0 && strconv.FormatInt(pull, 10) == parts[2]
	}
	if strings.HasPrefix(r.URL.Path, base) && len(parts) == 3 && parts[0] == "workers" && browserSessionIdentity.MatchString(parts[1]) && (parts[2] == "retire" || parts[2] == "rename" || parts[2] == "type") {
		return true
	}
	if strings.HasPrefix(r.URL.Path, base) && len(parts) == 3 && parts[0] == "my-questions" && parts[2] == "answers" {
		return browserSessionIdentity.MatchString(parts[1])
	}
	if r.URL.Path == base+"question-devices" || strings.HasPrefix(r.URL.Path, base) && len(parts) == 3 && parts[0] == "question-devices" && parts[2] == "remove" {
		return len(parts) == 1 || browserSessionIdentity.MatchString(parts[1])
	}
	return strings.HasPrefix(r.URL.Path, base) && len(parts) == 3 && parts[0] == "messages" && browserSessionIdentity.MatchString(parts[1]) && (parts[2] == "seen" || parts[2] == "ack")
}

// browserRoleChange matches the two role writes on a worker's page: who holds a
// project role, and a worker's role brief. Like the API, both need project
// write, not management.
func browserRoleChange(r *http.Request, project string) bool {
	tail, inProject := strings.CutPrefix(r.URL.Path, "/api/v1/projects/"+project+"/")
	if !inProject || r.Method != http.MethodPut {
		return false
	}
	parts := strings.Split(tail, "/")
	return len(parts) == 2 && parts[0] == "roles" && browserRoleName.MatchString(parts[1]) ||
		len(parts) == 3 && parts[0] == "workers" && browserSessionIdentity.MatchString(parts[1]) && parts[2] == "role-brief"
}

// browserManagerRoute lists the project lifecycle routes that a manager's
// browser session (CanEditPresentation) may use; see
// docs/project-lifecycle.md. Each handler still checks project management.
func browserManagerRoute(r *http.Request, project string) bool {
	root := "/api/v1/projects/" + project
	base := root + "/"
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, base), "/")
	inProject := strings.HasPrefix(r.URL.Path, base)
	switch r.Method {
	case http.MethodGet:
		return r.URL.Path == base+"credentials" || r.URL.Path == base+"publication"
	case http.MethodPut:
		if r.URL.Path == base+"publication" {
			return true
		}
		if inProject && len(parts) == 3 && parts[0] == "jobs" && browserSessionIdentity.MatchString(parts[1]) && parts[2] == "visitors" {
			return true
		}
		// credentials/{id} changes a grant's permissions; credentials/{id}/label names it.
		return inProject && (len(parts) == 2 || len(parts) == 3 && parts[2] == "label") && parts[0] == "credentials" && browserSessionIdentity.MatchString(parts[1])
	case http.MethodDelete:
		return r.URL.Path == root || inProject && len(parts) == 2 && parts[0] == "credentials" && browserSessionIdentity.MatchString(parts[1])
	case http.MethodPost:
		switch {
		case r.URL.Path == base+"archive", r.URL.Path == base+"restore", r.URL.Path == base+"workers", r.URL.Path == base+"publication/preview", r.URL.Path == base+"publication/unpublish":
			return true
		case inProject && len(parts) == 2 && parts[0] == "credentials" && browserSessionIdentity.MatchString(parts[1]):
			return true
		case inProject && len(parts) == 3 && parts[0] == "workers" && browserSessionIdentity.MatchString(parts[1]) && parts[2] == "restore":
			return true
		}
	}
	return false
}
