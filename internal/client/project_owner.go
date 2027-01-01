package client

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"math"
	"net/http"
	"net/url"

	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ReviewPolicy struct {
	PausedChannels                 []string             `json:"paused_channels"`
	RequiredChannels               []string             `json:"required_channels"`
	MaxReviewFiles                 int64                `json:"max_review_files"`
	RoundDefaults                  *ReviewRoundDefaults `json:"round_defaults,omitempty"`
	BlockReviewsOnIncomingFindings *bool                `json:"block_reviews_on_incoming_findings,omitempty"`
}
type ReviewPolicyRecord struct {
	ProjectID  string       `json:"project_id"`
	Revision   int64        `json:"revision"`
	ActorID    string       `json:"actor_id"`
	RecordedAt string       `json:"recorded_at"`
	Policy     ReviewPolicy `json:"policy"`
}
type ConfigureReviewPolicyRequest struct {
	RoundSizeTiers                 *reviewtiers.Table   `json:"round_size_tiers,omitempty"`
	ExpectedRevision               int64                `json:"expected_revision"`
	PausedChannels                 []string             `json:"paused_channels"`
	RequiredChannels               []string             `json:"required_channels"`
	MaxReviewFiles                 int64                `json:"max_review_files"`
	RoundDefaults                  *ReviewRoundDefaults `json:"round_defaults,omitempty"`
	BlockReviewsOnIncomingFindings *bool                `json:"block_reviews_on_incoming_findings,omitempty"`
}
type ConfigureReviewExecutionRequest struct {
	ExpectedRevision int64    `json:"expected_revision"`
	CapabilityID     string   `json:"capability_id"`
	Mode             string   `json:"mode"`
	QueueSortMode    string   `json:"queue_sort_mode,omitempty"`
	Queue            []int64  `json:"queue"`
	Channels         []string `json:"channels"`
	Paused           bool     `json:"paused"`
}
type CreateWorkerRequest struct {
	Name string `json:"name"`
}
type WorkerCreateReceipt struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Outcome  string `json:"outcome"`
}
type GrantProjectCredentialRequest struct {
	ConnectorWorkerID string   `json:"connector_worker_id,omitempty"`
	AnyWorker         bool     `json:"any_worker,omitempty"`
	TokenSHA256       string   `json:"token_sha256"`
	Permissions       []string `json:"permissions"`
}
type ProjectCredentialReceipt struct {
	ConnectorWorkerID string `json:"connector_worker_id,omitempty"`
	ID                string `json:"id"`
	PrincipalID       string `json:"principal_id,omitempty"`
	ProjectID         string `json:"project_id"`
	Outcome           string `json:"outcome"`
}

func ownerChannels(values []string) bool {
	if values == nil || len(values) < 1 || len(values) > 2 {
		return false
	}
	seen := map[string]bool{}
	for _, v := range values {
		if !oneReviewOf(v, "cli", "hosted") || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}
func ownerText(s string, max int, multiline bool) bool {
	if !utf8.ValidString(s) || len(s) < 1 || len(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
			return false
		}
	}
	return true
}
func ValidateConfigureReviewPolicy(r ConfigureReviewPolicyRequest) error {
	if r.PausedChannels == nil || len(r.PausedChannels) > 2 || !validPausedChannels(r.PausedChannels) || r.ExpectedRevision < 0 || r.ExpectedRevision == math.MaxInt64 || !ownerChannels(r.RequiredChannels) || r.MaxReviewFiles < 0 || r.MaxReviewFiles > 100000 || !validReviewRoundDefaults(r.RoundDefaults) || !reviewtiers.Valid(r.RoundSizeTiers) || r.RoundDefaults != nil && r.RoundSizeTiers != nil {
		return mutationValidation()
	}
	return nil
}
func ValidateConfigureReviewExecution(r ConfigureReviewExecutionRequest) error {
	if r.ExpectedRevision < 0 || r.ExpectedRevision == math.MaxInt64 || !validExecutionIdentifier(r.CapabilityID) || !oneReviewOf(r.Mode, "independent", "stacked") || r.QueueSortMode != "" && !oneReviewOf(r.QueueSortMode, "auto", "manual") || r.Queue == nil || !ownerChannels(r.Channels) {
		return mutationValidation()
	}
	if body, err := json.Marshal(r); err != nil || len(body) > 256<<10 {
		return mutationValidation()
	}

	seen := map[int64]bool{}
	for _, n := range r.Queue {
		if !validPullNumber(n) || seen[n] {
			return mutationValidation()
		}
		seen[n] = true
	}
	return nil
}

func ValidateCreateWorker(r CreateWorkerRequest) error {
	if !ownerText(r.Name, 200, false) {
		return mutationValidation()
	}
	return nil
}
func ValidateGrantProjectCredential(r GrantProjectCredentialRequest) error {
	if r.ConnectorWorkerID != "" && (r.AnyWorker || !validID(r.ConnectorWorkerID)) || len(r.TokenSHA256) != 64 || !lowerHex(r.TokenSHA256) || r.Permissions == nil || len(r.Permissions) < 1 || len(r.Permissions) > 3 {
		return mutationValidation()
	}
	seen := map[string]bool{}
	for _, p := range r.Permissions {
		if !oneReviewOf(p, "read", "write", "manage") || seen[p] {
			return mutationValidation()
		}
		seen[p] = true
	}
	if !seen["read"] && !seen["manage"] {
		return mutationValidation()
	}
	return nil
}
func lowerHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
func (c *Client) ReviewPolicy(ctx context.Context) (ReviewPolicyRecord, error) {
	var v ReviewPolicyRecord
	err := c.requestBounded(ctx, http.MethodGet, c.projectPath("reviews", "policy"), nil, true, "", nil, http.StatusOK, false, &v, 8<<10, decodeResponse)
	if err != nil {
		return v, err
	}
	if !c.validReviewPolicyRecord(v) {
		return ReviewPolicyRecord{}, invalidResponse()
	}
	return v, nil
}
func (c *Client) ConfigureReviewPolicy(ctx context.Context, key string, r ConfigureReviewPolicyRequest) (ReviewRequestReceipt, error) {
	var v reviewRequestReceiptWithoutSize
	if !validMutationKey(key) || ValidateConfigureReviewPolicy(r) != nil {
		return v.receipt(), mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "policy"), key, r, http.StatusOK, &v); err != nil {
		return v.receipt(), err
	}
	if v.ID != c.identity.ProjectID || v.State != "policy_configured" || v.Revision != r.ExpectedRevision+1 {
		return ReviewRequestReceipt{}, unknownMutation("invalid_response", "The policy receipt was invalid; retain the original key and request.", 200)
	}
	return v.receipt(), nil
}
func (c *Client) ConfigureReviewExecution(ctx context.Context, key string, r ConfigureReviewExecutionRequest) (ReviewRequestReceipt, error) {
	var v reviewRequestReceiptWithoutSize
	if !validMutationKey(key) || ValidateConfigureReviewExecution(r) != nil {
		return v.receipt(), mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "execution", "configuration"), key, r, http.StatusCreated, &v); err != nil {
		return v.receipt(), err
	}
	if v.ID != c.identity.ProjectID || v.State != "configured" || v.Revision != r.ExpectedRevision+1 {
		return ReviewRequestReceipt{}, unknownMutation("invalid_response", "The execution receipt was invalid; retain the original key and request.", 201)
	}
	return v.receipt(), nil
}

func (c *Client) CreateWorker(ctx context.Context, key string, r CreateWorkerRequest) (WorkerCreateReceipt, error) {
	var v WorkerCreateReceipt
	if !validMutationKey(key) || ValidateCreateWorker(r) != nil {
		return v, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("workers"), key, r, http.StatusOK, &v); err != nil {
		return v, err
	}
	if !validID(v.ID) || v.Revision != 1 || v.Outcome != "created" {
		return WorkerCreateReceipt{}, unknownMutation("invalid_response", "The worker receipt was invalid; retain original name and key.", 200)
	}
	return v, nil
}
func (c *Client) GrantProjectCredential(ctx context.Context, key string, r GrantProjectCredentialRequest) (ProjectCredentialReceipt, error) {
	var v ProjectCredentialReceipt
	if !validMutationKey(key) || ValidateGrantProjectCredential(r) != nil {
		return v, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("credentials"), key, r, http.StatusOK, &v); err != nil {
		return v, err
	}
	if !validID(v.ID) || !validID(v.PrincipalID) || v.ConnectorWorkerID != r.ConnectorWorkerID || v.Outcome != "granted" || !c.validMutationProject(ctx, v.ProjectID) {
		return ProjectCredentialReceipt{}, unknownMutation("invalid_response", "The credential receipt was invalid; retain the digest, permissions and key.", 200)
	}
	return v, nil
}
func (c *Client) RevokeProjectCredential(ctx context.Context, key, id string) (ProjectCredentialReceipt, error) {
	var v ProjectCredentialReceipt
	if !validMutationKey(key) || !validID(id) {
		return v, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodDelete, c.projectPath("credentials", id), key, struct{}{}, http.StatusOK, &v); err != nil {
		return v, err
	}
	if v.ID != id || v.PrincipalID != "" || v.Outcome != "revoked" || !c.validMutationProject(ctx, v.ProjectID) {
		return ProjectCredentialReceipt{}, unknownMutation("invalid_response", "The revoke receipt was invalid; retain the credential ID and key.", 200)
	}
	return v, nil
}

type UpdateProjectCredentialRequest struct {
	ExpectedPermissions []string `json:"expected_permissions"`
	Permissions         []string `json:"permissions"`
	ConnectorWorkerID   string   `json:"connector_worker_id,omitempty"`
	AnyWorker           bool     `json:"any_worker,omitempty"`
}
type ProjectCredentialUpdateReceipt struct {
	ID          string   `json:"id"`
	ProjectID   string   `json:"project_id"`
	Outcome     string   `json:"outcome"`
	Permissions []string `json:"permissions"`
}

func ValidateUpdateProjectCredential(id string, r UpdateProjectCredentialRequest) error {
	if !validID(id) || ValidateGrantProjectCredential(GrantProjectCredentialRequest{TokenSHA256: strings.Repeat("a", 64), Permissions: r.ExpectedPermissions}) != nil || ValidateGrantProjectCredential(GrantProjectCredentialRequest{TokenSHA256: strings.Repeat("a", 64), Permissions: r.Permissions, ConnectorWorkerID: r.ConnectorWorkerID, AnyWorker: r.AnyWorker}) != nil {
		return mutationValidation()
	}
	return nil
}
func normalizedPermissions(p []string) []string {
	read, write, manage := false, false, false
	for _, v := range p {
		switch v {
		case "read":
			read = true
		case "write":
			write = true
		case "manage":
			read, write, manage = true, true, true
		}
	}
	r := []string{}
	if read {
		r = append(r, "read")
	}
	if write {
		r = append(r, "write")
	}
	if manage {
		r = append(r, "manage")
	}
	return r
}
func (c *Client) UpdateProjectCredential(ctx context.Context, key, id string, r UpdateProjectCredentialRequest) (ProjectCredentialUpdateReceipt, error) {
	var v ProjectCredentialUpdateReceipt
	if !validMutationKey(key) || ValidateUpdateProjectCredential(id, r) != nil {
		return v, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("credentials", id), key, r, http.StatusOK, &v); err != nil {
		return v, projectCredentialError(err, id)
	}
	want := normalizedPermissions(r.Permissions)
	if v.ID != id || !oneReviewOf(v.Outcome, "updated", "unchanged") || !slices.Equal(v.Permissions, want) || !c.validMutationProject(ctx, v.ProjectID) {
		return ProjectCredentialUpdateReceipt{}, unknownMutation("invalid_response", "The access update receipt was invalid; preserve original credential ID, permissions and key.", 200)
	}
	return v, nil
}

// selectedWorker changes the resource selector, never the authenticated acting identity.
func (c *Client) selectedWorker(selected []string) (string, error) {
	if len(selected) > 1 {
		return "", validation()
	}
	worker := c.identity.WorkerID
	if len(selected) == 1 && selected[0] != "" {
		worker = selected[0]
	}
	if !validID(worker) {
		return "", validation()
	}
	return worker, nil
}

func safeCredentialPermissionDetails(object map[string]any) map[string]any {
	id, ok := object["credential_id"].(string)
	if !ok || !validID(id) {
		return nil
	}
	raw, ok := object["current_permissions"].([]any)
	if !ok {
		return nil
	}
	var permissions []string
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			return nil
		}
		permissions = append(permissions, s)
	}
	if ValidateGrantProjectCredential(GrantProjectCredentialRequest{TokenSHA256: strings.Repeat("a", 64), Permissions: permissions}) != nil || strings.Join(permissions, ",") != strings.Join(normalizedPermissions(permissions), ",") {
		return nil
	}
	return map[string]any{"credential_id": id, "current_permissions": permissions}
}

func projectCredentialError(err error, id string) error {
	var e *Error
	if !errors.As(err, &e) || e.Code != "credential_permissions_changed" || e.OutcomeUnknown {
		return err
	}
	details, ok := e.Details.(map[string]any)
	if !ok || details["credential_id"] != id {
		return fail("invalid_response", "The service returned an unverifiable permission conflict.", "Preserve the intended credential change and verify the selected service; no new key was generated.", 409)
	}
	e.Message = "The selected credential's project permissions changed."
	e.Action = "Compare returned current_permissions with the intended change. If still appropriate, use that set as expected_permissions with a new explicit key. This refused request changed no permissions."
	return e
}

func validPausedChannels(values []string) bool {
	seen := map[string]bool{}
	for _, value := range values {
		if !oneReviewOf(value, "cli", "hosted") || seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

type ReviewRoundBounds struct {
	Minimum int64 `json:"minimum"`
	Maximum int64 `json:"maximum"`
}

// ReviewRoundDefaults affect only the first installation of a PR/channel control.
type ReviewRoundDefaults struct {
	Hosted ReviewRoundBounds `json:"hosted"`
	CLI    ReviewRoundBounds `json:"cli"`
}

func (d *ReviewRoundDefaults) UnmarshalJSON(body []byte) error {
	type plain ReviewRoundDefaults
	var value plain
	if strictjson.Decode(body, &value) != nil {
		return strictjson.ErrSyntax
	}
	var channels map[string]map[string]json.RawMessage
	if json.Unmarshal(body, &channels) != nil || len(channels) != 2 {
		return strictjson.ErrSyntax
	}
	for _, channel := range []string{"hosted", "cli"} {
		bounds := channels[channel]
		if len(bounds) != 2 || string(bounds["minimum"]) == "null" || len(bounds["minimum"]) == 0 || string(bounds["maximum"]) == "null" || len(bounds["maximum"]) == 0 {
			return strictjson.ErrSyntax
		}
	}
	*d = ReviewRoundDefaults(value)
	return nil
}

func validReviewRoundDefaults(value *ReviewRoundDefaults) bool {
	if value == nil {
		return true
	}
	for _, bounds := range []ReviewRoundBounds{value.Hosted, value.CLI} {
		if bounds.Minimum < 0 || bounds.Maximum < 1 || bounds.Maximum > 1000 || bounds.Minimum > bounds.Maximum {
			return false
		}
	}
	return true
}

const effectivePolicyUnconfigured = "unconfigured"

type unconfiguredEffectiveReviewPolicy struct {
	ProjectID string `json:"project_id"`
	State     string `json:"state"`
}

type EffectiveReviewPolicyRecord struct {
	// State is "unconfigured" when there is no effective review policy.
	// Configured responses do not carry a state field.
	State string `json:"-"`
	configuredEffectiveReviewPolicy
}

type configuredEffectiveReviewPolicy struct {
	ProjectID              string             `json:"project_id"`
	Revision               int64              `json:"revision"`
	ActorID                string             `json:"actor_id"`
	RecordedAt             string             `json:"recorded_at"`
	Policy                 ReviewPolicy       `json:"policy"`
	RoundSizeTiers         *reviewtiers.Table `json:"round_size_tiers,omitempty"`
	EffectiveRoundDefaults *struct {
		Mode     string              `json:"mode"`
		Fallback ReviewRoundDefaults `json:"fallback"`
		Tiers    *reviewtiers.Table  `json:"tiers,omitempty"`
	} `json:"effective_round_defaults"`
}

func (v EffectiveReviewPolicyRecord) MarshalJSON() ([]byte, error) {
	if v.State == effectivePolicyUnconfigured {
		return json.Marshal(unconfiguredEffectiveReviewPolicy{ProjectID: v.ProjectID, State: v.State})
	}
	return json.Marshal(v.configuredEffectiveReviewPolicy)
}

func decodeEffectiveReviewPolicy(data []byte, dst any) error {
	var unconfigured unconfiguredEffectiveReviewPolicy
	if err := decodeResponse(data, &unconfigured); err == nil && unconfigured.State == effectivePolicyUnconfigured {
		v := dst.(*EffectiveReviewPolicyRecord)
		v.ProjectID, v.State = unconfigured.ProjectID, unconfigured.State
		return nil
	}
	return decodeResponse(data, &dst.(*EffectiveReviewPolicyRecord).configuredEffectiveReviewPolicy)
}

func (c *Client) validReviewPolicyRecord(v ReviewPolicyRecord) bool {
	return v.ProjectID == c.identity.ProjectID && v.Revision >= 1 && validID(v.ActorID) && validJobProgressTime(v.RecordedAt) && ownerChannels(v.Policy.RequiredChannels) &&
		v.Policy.PausedChannels != nil && validPausedChannels(v.Policy.PausedChannels) && v.Policy.MaxReviewFiles >= 0 && v.Policy.MaxReviewFiles <= 100000 &&
		validReviewRoundDefaults(v.Policy.RoundDefaults)
}

func (c *Client) ReadEffectiveReviewPolicy(ctx context.Context) (EffectiveReviewPolicyRecord, error) {
	var v EffectiveReviewPolicyRecord
	query := url.Values{"view": {"effective_round_defaults"}}
	err := c.requestBounded(ctx, http.MethodGet, c.projectPath("reviews", "policy"), query, true, "", nil, http.StatusOK, false, &v, 8<<10, decodeEffectiveReviewPolicy)
	if err != nil {
		return v, err
	}
	if v.State == effectivePolicyUnconfigured {
		if v.ProjectID != c.identity.ProjectID {
			return EffectiveReviewPolicyRecord{}, invalidResponse()
		}
		return v, nil
	}
	d := v.EffectiveRoundDefaults
	if !c.validReviewPolicyRecord(ReviewPolicyRecord{ProjectID: v.ProjectID, Revision: v.Revision, ActorID: v.ActorID, RecordedAt: v.RecordedAt, Policy: v.Policy}) || d == nil || !validReviewRoundDefaults(&d.Fallback) || !reviewtiers.Valid(d.Tiers) || !reviewtiers.Valid(v.RoundSizeTiers) {
		return EffectiveReviewPolicyRecord{}, invalidResponse()
	}
	switch d.Mode {
	case "fixed":
		if v.Policy.RoundDefaults == nil || *v.Policy.RoundDefaults != d.Fallback || d.Tiers != nil || v.RoundSizeTiers != nil {
			return EffectiveReviewPolicyRecord{}, invalidResponse()
		}
	case "project_tiers":
		if v.Policy.RoundDefaults != nil || d.Tiers == nil || v.RoundSizeTiers == nil || *d.Tiers != *v.RoundSizeTiers {
			return EffectiveReviewPolicyRecord{}, invalidResponse()
		}
	case "legacy":
		if v.Policy.RoundDefaults != nil || d.Tiers != nil || v.RoundSizeTiers != nil {
			return EffectiveReviewPolicyRecord{}, invalidResponse()
		}
	case "product_tiers":
		// Read compatible donors, but this slice does not activate product tiers.
		if v.Policy.RoundDefaults != nil || d.Tiers == nil || v.RoundSizeTiers != nil || *d.Tiers != reviewtiers.BuiltIn() {
			return EffectiveReviewPolicyRecord{}, invalidResponse()
		}
	default:
		return EffectiveReviewPolicyRecord{}, invalidResponse()
	}
	return v, nil
}
