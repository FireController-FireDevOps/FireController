package client

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

var (
	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)
	handlePattern     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

type CreateProjectRequest struct {
	Name       string `json:"name"`
	Repository string `json:"repository"`
	Handle     string `json:"handle,omitempty"`
	// WatchedBranches are the branches whose head CI the instance health
	// monitor watches, typically main and develop. Optional; none by default.
	WatchedBranches []string `json:"watched_branches,omitempty"`
}

type ProjectCreateReceipt struct {
	ID       string `json:"id"`
	Handle   string `json:"handle"`
	Revision int64  `json:"revision"`
	Outcome  string `json:"outcome"`
}

type ProjectSummary struct {
	ID           string `json:"id"`
	Handle       string `json:"handle"`
	Name         string `json:"name"`
	RepositoryID int64  `json:"github_repository_id"`
	Repository   string `json:"repository"`
	ArchivedAt   string `json:"archived_at,omitempty"`
}

type ProjectList struct {
	Items   []ProjectSummary `json:"items"`
	Cursor  string           `json:"cursor,omitempty"`
	HasMore bool             `json:"has_more"`
}

type ProjectArchiveReceipt struct {
	ID         string `json:"id"`
	Outcome    string `json:"outcome"`
	Archived   bool   `json:"archived"`
	ArchivedAt string `json:"archived_at,omitempty"`
}

type ProjectCredential struct {
	ID            string   `json:"id"`
	Label         string   `json:"label,omitempty"`
	Kind          string   `json:"kind"`
	Permissions   []string `json:"permissions"`
	WorkerIDs     []string `json:"worker_ids,omitempty"`
	OAuthClient   string   `json:"oauth_client,omitempty"`
	CreatedAt     string   `json:"created_at,omitempty"`
	LastUsedAt    string   `json:"last_used_at,omitempty"`
	Yours         bool     `json:"yours,omitempty"`
	OtherProjects []string `json:"other_projects,omitempty"`
}

type ProjectCredentialList struct {
	Items   []ProjectCredential `json:"items"`
	Cursor  string              `json:"cursor,omitempty"`
	HasMore bool                `json:"has_more"`
}

type AddProjectCredentialRequest struct {
	Permissions []string `json:"permissions"`
	WorkerIDs   []string `json:"worker_ids,omitempty"`
}

type AddProjectCredentialReceipt struct {
	ID          string   `json:"id"`
	ProjectID   string   `json:"project_id"`
	Outcome     string   `json:"outcome"`
	Permissions []string `json:"permissions"`
	WorkerIDs   []string `json:"worker_ids,omitempty"`
}

func ValidateCreateProject(r CreateProjectRequest) error {
	if !ownerText(r.Name, 200, false) || !repositoryPattern.MatchString(r.Repository) || r.Handle != "" && !handlePattern.MatchString(r.Handle) || !ValidWatchedBranches(r.WatchedBranches) {
		return validation()
	}
	return nil
}

func (c *Client) CreateProject(ctx context.Context, key string, r CreateProjectRequest) (ProjectCreateReceipt, error) {
	var v ProjectCreateReceipt
	if !validMutationKey(key) || ValidateCreateProject(r) != nil {
		return v, mutationValidation()
	}
	body, err := json.Marshal(r)
	if err != nil {
		return v, mutationValidation()
	}
	if err := c.request(ctx, http.MethodPost, []string{"api", "v1", "projects"}, nil, false, key, body, http.StatusOK, true, &v); err != nil {
		return v, err
	}
	if !validID(v.ID) || v.Handle == "" || v.Outcome != "created" {
		return ProjectCreateReceipt{}, unknownMutation("invalid_response", "The project receipt was invalid; retain the request and key.", 200)
	}
	return v, nil
}

func (c *Client) ListProjects(ctx context.Context, includeArchived bool, options PageOptions) (ProjectList, error) {
	query, err := pageQuery(options)
	if err != nil {
		return ProjectList{}, err
	}
	if includeArchived {
		query.Set("include_archived", "true")
	}
	var v ProjectList
	if err := c.get(ctx, []string{"api", "v1", "projects"}, query, false, &v); err != nil {
		return ProjectList{}, err
	}
	for _, p := range v.Items {
		// A listed ID is opaque response data, not a request path segment.
		if !cleanText(p.ID, 128) || strings.ContainsFunc(p.ID, unicode.IsControl) || p.Handle == "" {
			return ProjectList{}, invalidResponse()
		}
	}
	return v, nil
}

func (c *Client) setArchived(ctx context.Context, key string, archive bool) (ProjectArchiveReceipt, error) {
	var v ProjectArchiveReceipt
	if !validMutationKey(key) {
		return v, mutationValidation()
	}
	action := "restore"
	if archive {
		action = "archive"
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath(action), key, struct{}{}, http.StatusOK, &v); err != nil {
		return v, err
	}
	if v.ID != c.identity.ProjectID || v.Archived != archive {
		return ProjectArchiveReceipt{}, unknownMutation("invalid_response", "The archive receipt was invalid; retain the key.", 200)
	}
	return v, nil
}

type ProjectRepositoryReceipt struct {
	ID                 string `json:"id"`
	Repository         string `json:"repository"`
	PreviousRepository string `json:"previous_repository"`
	Outcome            string `json:"outcome"`
}

// ValidateRepositoryName validates a repository selector without any service request.
func ValidateRepositoryName(repository string) error {
	if !repositoryPattern.MatchString(repository) || strings.HasSuffix(repository, "/.") || strings.HasSuffix(repository, "/..") {
		return mutationValidation()
	}
	return nil
}

// matchesProjectReceipt keeps the exact saved project identity for connector
// clients and direct canonical IDs. A local stable handle can instead name a
// canonical project: verify the mismatch through the authorized project read,
// never by accepting the receipt's ID alone or changing the selected profile.
func (c *Client) matchesProjectReceipt(ctx context.Context, id string) (bool, error) {
	expected := c.identity.ProjectID
	if id == expected {
		return true, nil
	}
	if c.expectedConnector != "" || !handlePattern.MatchString(expected) || !ValidConnectorProjectID(id) {
		return false, nil
	}
	var project ProjectSummary
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath(), nil, true, "", nil, http.StatusOK, false, &project, 8<<10, decodeResponse); err != nil {
		return false, err
	}
	return project.ID == id && project.Handle == expected, nil
}

// FollowProjectRepository records a rename or transfer of the same verified repository.
func (c *Client) FollowProjectRepository(ctx context.Context, key, repository string) (ProjectRepositoryReceipt, error) {
	var v ProjectRepositoryReceipt
	if !validMutationKey(key) || ValidateRepositoryName(repository) != nil {
		return v, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("repository"), key, map[string]string{"repository": repository}, http.StatusOK, &v); err != nil {
		return v, err
	}
	matches, matchErr := c.matchesProjectReceipt(ctx, v.ID)
	if matchErr != nil || !matches || ValidateRepositoryName(v.Repository) != nil || ValidateRepositoryName(v.PreviousRepository) != nil ||
		(v.Outcome != "updated" && v.Outcome != "unchanged") || (v.Outcome == "unchanged") != (v.Repository == v.PreviousRepository) {
		return ProjectRepositoryReceipt{}, unknownMutation("invalid_response", "The repository receipt was invalid; retain the original request and key.", 200)
	}
	return v, nil
}

func (c *Client) ArchiveProject(ctx context.Context, key string) (ProjectArchiveReceipt, error) {
	return c.setArchived(ctx, key, true)
}

func (c *Client) RestoreProject(ctx context.Context, key string) (ProjectArchiveReceipt, error) {
	return c.setArchived(ctx, key, false)
}

func (c *Client) ProjectCredentials(ctx context.Context) (ProjectCredentialList, error) {
	return c.ProjectCredentialsPage(ctx, "")
}

// ProjectCredentialsPage follows a server-issued cursor for the same credential and project.
func (c *Client) ProjectCredentialsPage(ctx context.Context, cursor string) (ProjectCredentialList, error) {
	query, err := pageQuery(PageOptions{Cursor: cursor})
	if err != nil {
		return ProjectCredentialList{}, err
	}
	var v ProjectCredentialList
	if err := c.get(ctx, c.projectPath("credentials"), query, true, &v); err != nil {
		return ProjectCredentialList{}, err
	}
	if !validProjectCredentialPage(v, cursor) {
		return ProjectCredentialList{}, invalidResponse()
	}
	return v, nil
}

func validProjectCredentialPage(v ProjectCredentialList, cursor string) bool {
	if v.Items == nil || len(v.Items) > 200 || len(v.Cursor) > 4096 ||
		v.HasMore != (v.Cursor != "") || (v.HasMore && (len(v.Items) != 200 || v.Cursor == cursor)) {
		return false
	}
	for i, item := range v.Items {
		if !validID(item.ID) || item.Kind != "personal" && item.Kind != "connector" || i > 0 && v.Items[i-1].ID >= item.ID {
			return false
		}
		for j, handle := range item.OtherProjects {
			if !handlePattern.MatchString(handle) || j > 0 && item.OtherProjects[j-1] >= handle {
				return false
			}
		}
	}
	return true
}

func ValidateAddProjectCredential(id string, r AddProjectCredentialRequest) error {
	if !validID(id) || len(normalizedPermissions(r.Permissions)) == 0 || len(r.WorkerIDs) > 16 {
		return validation()
	}
	for _, w := range r.WorkerIDs {
		if w != "*" && !validID(w) {
			return validation()
		}
	}
	return nil
}

func (c *Client) AddProjectCredential(ctx context.Context, key, id string, r AddProjectCredentialRequest) (AddProjectCredentialReceipt, error) {
	var v AddProjectCredentialReceipt
	if !validMutationKey(key) || ValidateAddProjectCredential(id, r) != nil {
		return v, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("credentials", id), key, r, http.StatusOK, &v); err != nil {
		return v, err
	}
	if v.ID != id || v.ProjectID != c.identity.ProjectID || v.Outcome != "added" {
		return AddProjectCredentialReceipt{}, unknownMutation("invalid_response", "The credential receipt was invalid; retain the credential ID, permissions and key.", 200)
	}
	return v, nil
}

type CredentialLabelReceipt struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Label   string `json:"label,omitempty"`
}

// ValidateCredentialLabel accepts 1-80 characters without surrounding spaces,
// or an empty label to clear it.
func ValidateCredentialLabel(id, label string) error {
	if !validID(id) || label != "" && !ownerText(label, 80, false) {
		return validation()
	}
	return nil
}

func (c *Client) LabelProjectCredential(ctx context.Context, key, id, label string) (CredentialLabelReceipt, error) {
	var v CredentialLabelReceipt
	if !validMutationKey(key) || ValidateCredentialLabel(id, label) != nil {
		return v, mutationValidation()
	}
	body := struct {
		Label string `json:"label"`
	}{label}
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("credentials", id, "label"), key, body, http.StatusOK, &v); err != nil {
		return v, err
	}
	want := "labeled"
	if label == "" {
		want = "cleared"
	}
	if v.ID != id || (v.Outcome != want && v.Outcome != "unchanged") {
		return CredentialLabelReceipt{}, unknownMutation("invalid_response", "The label receipt was invalid; retain the credential ID, label and key.", 200)
	}
	return v, nil
}
