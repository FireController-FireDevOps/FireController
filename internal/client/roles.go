package client

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"regexp"
)

// ProjectRole is one named responsibility pointing at one worker. State is
// held, vacant or vacant_holder_retired. See docs/project-roles.md.
type ProjectRole struct {
	Role      string `json:"role"`
	WorkerID  string `json:"worker_id"`
	State     string `json:"state"`
	Revision  int64  `json:"revision"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type ProjectRoles struct {
	ProjectID string        `json:"project_id"`
	Items     []ProjectRole `json:"items"`
}

type SetProjectRoleRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	WorkerID         string `json:"worker_id"`
}

type ProjectRoleChange struct {
	Revision    int64  `json:"revision"`
	WorkerID    string `json:"worker_id"`
	ActorID     string `json:"actor_id"`
	ActorWorker string `json:"actor_worker_id"`
	CreatedAt   string `json:"created_at"`
}

type ProjectRoleHistory struct {
	Role    string              `json:"role"`
	Items   []ProjectRoleChange `json:"items"`
	Cursor  string              `json:"cursor"`
	HasMore bool                `json:"has_more"`
}

var roleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ValidRoleName is the local role-name check.
func ValidRoleName(name string) bool { return roleNamePattern.MatchString(name) }

// A role holder is retained identity data or a JSON field, not a route selector.
// Match Inbox's exact bounded worker ID contract for role assignments.
func validRoleWorkerID(value string) bool { return cleanText(value, 256) }

// ValidRoleWorkerID admits a nonempty role-assignment holder field, not a route selector.
func ValidRoleWorkerID(value string) bool { return validRoleWorkerID(value) }

func validRole(r ProjectRole) bool {
	if r.Revision == 0 && r.UpdatedAt != "" || r.Revision > 0 && !validJobProgressTime(r.UpdatedAt) {
		return false
	}
	switch r.State {
	case "vacant":
		return r.WorkerID == "" && r.Revision >= 0
	case "held", "vacant_holder_retired":
		return validRoleWorkerID(r.WorkerID) && r.Revision > 0
	}
	return false
}

func (c *Client) ProjectRoles(ctx context.Context) (ProjectRoles, error) {
	var value ProjectRoles
	if err := c.request(ctx, http.MethodGet, c.projectPath("roles"), nil, true, "", nil, http.StatusOK, false, &value); err != nil {
		return ProjectRoles{}, err
	}
	if value.ProjectID != c.identity.ProjectID || value.Items == nil || len(value.Items) > 64 {
		return ProjectRoles{}, invalidResponse()
	}
	seen := map[string]bool{}
	for _, role := range value.Items {
		if seen[role.Role] || !ValidRoleName(role.Role) || !validRole(role) {
			return ProjectRoles{}, invalidResponse()
		}
		seen[role.Role] = true
	}
	return value, nil
}

func (c *Client) SetProjectRole(ctx context.Context, key, role string, request SetProjectRoleRequest) (ProjectRole, error) {
	if !validMutationKey(key) || !ValidRoleName(role) || request.ExpectedRevision < 0 || request.ExpectedRevision == math.MaxInt64 || request.WorkerID != "" && !validRoleWorkerID(request.WorkerID) {
		return ProjectRole{}, mutationValidation()
	}
	var value ProjectRole
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("roles", role), key, request, http.StatusOK, &value); err != nil {
		return ProjectRole{}, err
	}
	if value.Role != role || !validRole(value) || value.WorkerID != request.WorkerID || value.Revision != request.ExpectedRevision && value.Revision != request.ExpectedRevision+1 {
		return ProjectRole{}, unknownMutation("invalid_response", "The service returned an invalid role receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}

func (c *Client) ProjectRoleHistory(ctx context.Context, role string, options PageOptions) (ProjectRoleHistory, error) {
	if !ValidRoleName(role) || options.Cursor != "" && !validOpaqueCursor(options.Cursor) {
		return ProjectRoleHistory{}, mutationValidation()
	}
	query, err := pageQuery(options)
	if err != nil {
		return ProjectRoleHistory{}, err
	}
	if query == nil {
		query = url.Values{}
	}
	if options.Limit == 0 {
		options.Limit = 20
	}
	var value ProjectRoleHistory
	if err := c.request(ctx, http.MethodGet, c.projectPath("roles", role, "history"), query, true, "", nil, http.StatusOK, false, &value); err != nil {
		return ProjectRoleHistory{}, err
	}
	page := Page[ProjectRoleChange]{Items: value.Items, Cursor: value.Cursor, HasMore: value.HasMore}
	if value.Role != role || !validPage(page, options) || value.Cursor != "" && !validOpaqueCursor(value.Cursor) {
		return ProjectRoleHistory{}, invalidResponse()
	}
	var previous int64
	for _, item := range value.Items {
		if item.Revision < 1 || previous != 0 && item.Revision >= previous || item.WorkerID != "" && !validRoleWorkerID(item.WorkerID) || !validID(item.ActorID) || item.ActorWorker != "" && !validRetainedHealthWorkerID(item.ActorWorker) || !validJobProgressTime(item.CreatedAt) {
			return ProjectRoleHistory{}, invalidResponse()
		}
		previous = item.Revision
	}
	return value, nil
}
