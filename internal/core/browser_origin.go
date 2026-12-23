package core

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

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

var browserRoleName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

var browserHealthIssueID = regexp.MustCompile(`^health_issue_[0-9a-f]{32}$`)

// browserMutationAllowed is deliberately an allowlist independent of original
// credential authority. Newly registered handlers do not gain cookie access.
func browserMutationAllowed(r *http.Request, project string) bool {
	escaped := r.URL.EscapedPath()
	segments := browserRouteSegments(escaped)
	if segments == nil {
		return browserRetainedWorkerRetirement(r, project, escaped)
	}
	if len(segments) < 6 {
		return false
	}
	if segments[1] != "api" || segments[2] != "v1" || segments[3] != "projects" || segments[4] != project {
		return false
	}
	parts := segments[5:]
	if r.Method == http.MethodPut {
		return len(parts) == 1 && parts[0] == "presentation" ||
			len(parts) == 2 && parts[0] == "roles" && browserRoleName.MatchString(parts[1]) ||
			len(parts) == 3 && parts[0] == "workers" && browserRouteIdentity.MatchString(parts[1]) && parts[2] == "role-brief"
	}
	if r.Method != http.MethodPost {
		return false
	}
	if len(parts) == 1 {
		return parts[0] == "messages" || parts[0] == "workers"
	}
	if len(parts) == 4 && parts[0] == "health" && parts[1] == "issues" && parts[3] == "resolve" {
		return browserHealthIssueID.MatchString(parts[2])
	}
	if parts[0] == "reviews" {
		if len(parts) == 2 {
			switch parts[1] {
			case "scheduling":
				return true
			}
		}
		if len(parts) == 4 && parts[1] == "pulls" && parts[3] == "scheduling" {
			pull, err := strconv.ParseInt(parts[2], 10, 32)
			return err == nil && pull > 0 && strconv.FormatInt(pull, 10) == parts[2]
		}
	}
	if len(parts) == 3 && parts[0] == "workers" {
		switch parts[2] {
		case "retire":
			// Earlier layouts retain opaque worker IDs. Use the retained
			// worker bounds and keep the ID within one safe path segment.
			id := parts[1]
			if strings.Contains(id, `\`) {
				return browserRetainedWorkerRetirement(r, project, escaped)
			}
			return id != "." && id != ".." && validateWorkerPresenceIDs(parts[1:2], maxRetainedWorkerPresenceIDBytes, true) == nil
		case "rename":
			return browserRouteIdentity.MatchString(parts[1])
		}
	}
	return len(parts) == 3 && parts[0] == "messages" && browserRouteIdentity.MatchString(parts[1]) && (parts[2] == "seen" || parts[2] == "ack")
}

// Only the pre-existing presentation PUT requires the presentation/manager
// ceiling. Newly admitted role PUTs require the original write claim instead.
func browserMutationRequiresPresentation(r *http.Request, project string) bool {
	parts := browserRouteSegments(r.URL.EscapedPath())
	return r.Method == http.MethodPut && len(parts) == 6 && parts[1] == "api" && parts[2] == "v1" && parts[3] == "projects" && parts[4] == project && parts[5] == "presentation"
}

// ServeMux keeps an encoded slash or backslash inside its wildcard value. Only the
// registered retirement mutation may use that spelling: the handler and
// transaction still enforce current write authority and exact membership.
func browserRetainedWorkerRetirement(r *http.Request, project, escaped string) bool {
	if r.Method != http.MethodPost || r.Pattern != "POST /api/v1/projects/{project_id}/workers/{worker_id}/retire" {
		return false
	}
	parts := strings.SplitN(escaped, "/", 9)
	if len(parts) != 8 || parts[0] != "" {
		return false
	}
	// Match ServeMux's segment-by-segment decoding without widening the
	// wildcard exception beyond this exact registered route.
	for _, literal := range [...]struct {
		index int
		value string
	}{{1, "api"}, {2, "v1"}, {3, "projects"}, {5, "workers"}, {7, "retire"}} {
		decoded, err := url.PathUnescape(parts[literal.index])
		if err != nil || decoded != literal.value {
			return false
		}
	}
	pathProject, err := url.PathUnescape(parts[4])
	if err != nil || pathProject == "" || pathProject != project || pathProject != r.PathValue("project_id") ||
		pathProject == "." || pathProject == ".." || strings.ContainsAny(pathProject, "/\\") {
		return false
	}
	// The matched wildcard is one opaque worker identity. Re-splitting
	// its decoded contents would mistake retained ID bytes for URL segments.
	id, err := url.PathUnescape(parts[6])
	return err == nil && id == r.PathValue("worker_id") && strings.ContainsAny(id, `/\`) &&
		validateWorkerPresenceIDs([]string{id}, maxRetainedWorkerPresenceIDBytes, true) == nil
}

func browserRouteSegments(escaped string) []string {
	// ServeMux splits escaped route segments before decoding them. Match
	// the same boundaries so an encoded delimiter cannot alter the route.
	segments := strings.Split(escaped, "/")
	if len(segments) < 2 || segments[0] != "" {
		return nil
	}
	for i := 1; i < len(segments); i++ {
		part, err := url.PathUnescape(segments[i])
		if err != nil || strings.Contains(part, "/") {
			return nil
		}
		segments[i] = part
	}
	return segments
}
