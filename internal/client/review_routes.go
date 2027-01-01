package client

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewmodel"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// ReviewFindingRoute is receiver state attached to a stored source finding.
// Its decision and fix proof are independent of the source disposition.
type ReviewFindingRoute struct {
	Severity         string `json:"severity,omitempty"`
	SeverityReason   string `json:"severity_reason,omitempty"`
	ID               string `json:"id"`
	TargetPullNumber int64  `json:"target_pull_number"`
	Revision         int64  `json:"revision"`
	State            string `json:"state"`
	Disposition      string `json:"disposition"`
	Reason           string `json:"reason"`
	Actor            string `json:"actor"`
	DecidedAt        string `json:"decided_at"`
	FixSHA           string `json:"fix_sha"`
	ProofNote        string `json:"proof_note"`
	FixedAt          string `json:"fixed_at"`
}

type ReviewRoute = reviewmodel.ReviewRoute

// ReviewRouteDetail is a routed finding (Route, SourceAnchor, SourceFinding)
// or, when Entry is set, a route entry with no finding behind it. The service
// sends an entry alone, so the other three may be missing; ReviewFindingRoute
// still refuses a routed finding without them.
type ReviewRouteDetail struct {
	Route         ReviewRoute           `json:"route,omitempty,omitzero"`
	SourceAnchor  ReviewAnchor          `json:"source_anchor,omitempty,omitzero"`
	SourceFinding ReviewEvidenceFinding `json:"source_finding,omitempty,omitzero"`
	Entry         *ReviewRouteEntry     `json:"entry,omitempty"`
}

// ReviewRouteEntry is a known gap or outstanding item recorded on a PR, or
// unassigned with target 0. It takes the same receiving decisions and fixes.
type ReviewRouteEntry = reviewmodel.ReviewRouteEntry

// ReviewRouteEntryRequest creates an entry, or with RouteID and
// ExpectedRevision moves an existing unfixed entry to another target.
type ReviewRouteEntryRequest struct {
	Unassigned       bool   `json:"-"`
	RouteID          string `json:"route_id,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	Title            string `json:"title,omitempty"`
	Detail           string `json:"detail,omitempty"`
	OriginPullNumber int64  `json:"origin_pull_number,omitempty"`
	TargetPullNumber int64  `json:"target_pull_number"`
	Reason           string `json:"reason"`
}

const maxRouteEntryTitleBytes, maxRouteEntryDetailBytes = reviewprovider.MaxFindingTitleBytes, 16 << 10

func ValidateReviewRouteEntryRequest(r ReviewRouteEntryRequest) error {
	if (r.TargetPullNumber == 0) != r.Unassigned || !(r.TargetPullNumber == 0 || validPullNumber(r.TargetPullNumber)) || !controlText(r.Reason, 2048, true) {
		return mutationValidation()
	}
	if r.RouteID != "" {
		if ValidateReviewRouteID(r.RouteID) != nil || r.ExpectedRevision < 1 || !validControlRevision(r.ExpectedRevision) || r.Title != "" || r.Detail != "" || r.OriginPullNumber != 0 {
			return mutationValidation()
		}
		return nil
	}
	if r.ExpectedRevision != 0 || !controlText(r.Title, maxRouteEntryTitleBytes, true) || !controlText(r.Detail, maxRouteEntryDetailBytes, false) || r.OriginPullNumber != 0 && !validPullNumber(r.OriginPullNumber) || r.TargetPullNumber != 0 && r.TargetPullNumber == r.OriginPullNumber {
		return mutationValidation()
	}
	return nil
}

// CreateReviewRouteEntry records a route entry or retargets one.
func (c *Client) CreateReviewRouteEntry(ctx context.Context, key string, r ReviewRouteEntryRequest) (ReviewControlReceipt, error) {
	if !validMutationKey(key) || ValidateReviewRouteEntryRequest(r) != nil {
		return ReviewControlReceipt{}, mutationValidation()
	}
	var value ReviewControlReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "route-entries"), key, r, http.StatusOK, &value); err != nil {
		return ReviewControlReceipt{}, err
	}
	state, revision := "created", int64(1)
	if r.RouteID != "" {
		state, revision = "retargeted", r.ExpectedRevision+1
	}
	if ValidateReviewRouteID(value.ID) != nil || r.RouteID != "" && value.ID != r.RouteID || value.State != state || value.Revision != revision {
		return ReviewControlReceipt{}, unknownMutation("invalid_response", "The service returned an invalid route entry receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}

func validRouteEntry(e ReviewRouteEntry, id, project string) bool {
	return (e.TargetPullNumber == 0 || e.TargetPullNumber != e.OriginPullNumber) && e.ID == id && e.ProjectID == project && controlText(e.Title, maxRouteEntryTitleBytes, true) && controlText(e.Detail, maxRouteEntryDetailBytes, false) && e.OriginPullNumber >= 0 && (e.OriginPullNumber == 0 || validPullNumber(e.OriginPullNumber)) && controlText(e.RoutingReason, 2048, true) && validID(e.RoutingActorID) && controlTime(e.CreatedAt) && controlTime(e.UpdatedAt) && validRouteChronology(e.CreatedAt, e.UpdatedAt, e.DecidedAt, e.FixedAt) && validCompactFindingRoute(ReviewFindingRoute{ID: e.ID, TargetPullNumber: e.TargetPullNumber, Revision: e.Revision, State: "active", Disposition: e.Disposition, Reason: e.Reason, Actor: e.ActorID, DecidedAt: e.DecidedAt, FixSHA: e.FixSHA, ProofNote: e.ProofNote, FixedAt: e.FixedAt})
}

type ReviewFindingRouteSummary = reviewmodel.ReviewFindingRouteSummary

type ReviewRoutePage = reviewmodel.ReviewRoutePage

type ReviewRouteRequest struct {
	ExpectedRevision      int64  `json:"expected_revision"`
	Finding               int64  `json:"finding"`
	TargetPullNumber      int64  `json:"target_pull_number"`
	Reason                string `json:"reason"`
	ExpectedRouteRevision int64  `json:"expected_route_revision,omitempty"`
}

type ReviewRouteReceipt = reviewmodel.ReviewRouteReceipt

type ReviewRouteDecisionRequest struct {
	Severity         string `json:"severity,omitempty"`
	SeverityReason   string `json:"severity_reason,omitempty"`
	ExpectedRevision int64  `json:"expected_revision"`
	Disposition      string `json:"disposition"`
	Reason           string `json:"reason"`
}

type ReviewRouteFixRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	ExpectedSHA      string `json:"expected_sha"`
	FixSHA           string `json:"fix_sha"`
	ProofNote        string `json:"proof_note"`
}

func ValidateReviewRouteID(id string) error {
	if !validReviewOpaqueID(id, "review_route_") {
		return validation()
	}
	return nil
}
func ValidateReviewRouteRequest(r ReviewRouteRequest) error {
	if !validControlRevision(r.ExpectedRevision) || !validControlRevision(r.ExpectedRouteRevision) || r.Finding < 0 || r.Finding >= 100 || !(r.TargetPullNumber == 0 || validPullNumber(r.TargetPullNumber)) || !controlText(r.Reason, 2048, true) {
		return mutationValidation()
	}
	return nil
}
func ValidateReviewRouteDecisionRequest(r ReviewRouteDecisionRequest) error {
	if r.ExpectedRevision < 1 || !validControlRevision(r.ExpectedRevision) || !validSeverityInput(r.Severity, r.SeverityReason) || !oneReviewOf(r.Disposition, "accepted", "rejected") || !controlText(r.Reason, 2048, true) {
		return mutationValidation()
	}
	return nil
}
func ValidateReviewRouteFixRequest(r ReviewRouteFixRequest) error {
	if err := reviewFixSHAValidation("", r.ExpectedSHA, r.FixSHA); err != nil {
		return err
	}
	if r.ExpectedRevision < 1 || !validControlRevision(r.ExpectedRevision) || !controlText(r.ProofNote, 2048, true) {
		return mutationValidation()
	}
	return nil
}

func (c *Client) CreateReviewFindingRoute(ctx context.Context, key, evidenceID string, r ReviewRouteRequest) (ReviewRouteReceipt, error) {
	if !validMutationKey(key) || ValidateReviewEvidenceID(evidenceID) != nil || ValidateReviewRouteRequest(r) != nil {
		return ReviewRouteReceipt{}, mutationValidation()
	}
	var value ReviewRouteReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "evidence", evidenceID, "routes"), key, r, http.StatusOK, &value); err != nil {
		return ReviewRouteReceipt{}, err
	}
	if ValidateReviewRouteID(value.ID) != nil || value.State != "routed" || value.Revision != 1 || value.SourceRevision != r.ExpectedRevision+1 {
		return ReviewRouteReceipt{}, unknownMutation("invalid_response", "The service returned an invalid route receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}

func (c *Client) ReviewFindingRoute(ctx context.Context, id string) (ReviewRouteDetail, error) {
	if ValidateReviewRouteID(id) != nil {
		return ReviewRouteDetail{}, validation()
	}
	var value ReviewRouteDetail
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("reviews", "routes", id), nil, true, "", nil, http.StatusOK, false, &value, 4<<20, decodeReviewResponse); err != nil {
		return ReviewRouteDetail{}, err
	}
	if value.Entry != nil {
		if !validRouteEntry(*value.Entry, id, c.identity.ProjectID) || value.Route != (ReviewRoute{}) || value.SourceAnchor != (ReviewAnchor{}) || value.SourceFinding != (ReviewEvidenceFinding{}) {
			return ReviewRouteDetail{}, invalidResponse()
		}
		return value, nil
	}
	r, a, f := value.Route, value.SourceAnchor, value.SourceFinding
	if !validSeverityInput(r.Severity, r.SeverityReason) || r.ID != id || r.ProjectID != c.identity.ProjectID || r.RepositoryID <= 0 || ValidateReviewEvidenceID(r.SourceEvidenceID) != nil || r.Finding < 0 || r.Finding >= 100 || !validPullNumber(r.SourcePullNumber) || r.SourcePullNumber == r.TargetPullNumber || !controlHex(r.SourceHeadSHA, 40) || !controlText(r.RoutingReason, 2048, true) || !validID(r.RoutingActorID) || !controlTime(r.CreatedAt) || !controlTime(r.UpdatedAt) || !validControlAnchor(a) || a.RepositoryID != r.RepositoryID || a.PullNumber != r.SourcePullNumber || a.CandidateSHA != r.SourceHeadSHA || f.Finding != r.Finding || !validRouteSourceFinding(f) || !validCompactFindingRoute(ReviewFindingRoute{ID: r.ID, TargetPullNumber: r.TargetPullNumber, Revision: r.Revision, State: r.State, Disposition: r.Disposition, Reason: r.Reason, Actor: r.ActorID, DecidedAt: r.DecidedAt, FixSHA: r.FixSHA, ProofNote: r.ProofNote, FixedAt: r.FixedAt}) {
		return ReviewRouteDetail{}, invalidResponse()
	}
	if !validRouteChronology(r.CreatedAt, r.UpdatedAt, r.DecidedAt, r.FixedAt) {
		return ReviewRouteDetail{}, invalidResponse()
	}
	return value, nil
}

// Route entries and finding routes share the retained timestamp interval.
func validRouteChronology(createdAt, updatedAt string, stamps ...string) bool {
	created, createdErr := time.Parse(time.RFC3339Nano, createdAt)
	updated, updatedErr := time.Parse(time.RFC3339Nano, updatedAt)
	if createdErr != nil || updatedErr != nil || updated.Before(created) {
		return false
	}
	for _, stamp := range stamps {
		if stamp != "" {
			t, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil || t.Before(created) || t.After(updated) {
				return false
			}
		}
	}
	return true
}

func validRouteSourceFinding(f ReviewEvidenceFinding) bool {
	// Hosted replies identify their provider source. Other retained routes may
	// come from CLI, whose canonical parser accepts longer UTF-8 titles.
	titleLimit := reviewprovider.MaxFindingTitleBytes
	if f.Source != nil {
		titleLimit = 500
	}
	return controlText(f.Title, titleLimit, true) && controlText(f.Detail, reviewprovider.MaxFindingDetailBytes, false) && oneReviewOf(f.Severity, "info", "low", "medium", "high", "critical", "unknown") && (f.Path == "" || controlPath(f.Path)) && f.StartLine >= 0 && f.EndLine >= 0 && (f.StartLine == 0 || f.EndLine == 0 || f.EndLine >= f.StartLine)
}

// A stored finding may carry an explicitly unassigned route. The response
// shape checks require an explicit non-null target before this validation.
func validCompactFindingRoute(r ReviewFindingRoute) bool {
	if !validSeverityInput(r.Severity, r.SeverityReason) || ValidateReviewRouteID(r.ID) != nil || r.TargetPullNumber != 0 && !validPullNumber(r.TargetPullNumber) || r.Revision < 1 || !oneReviewOf(r.State, "active", "superseded") || !oneReviewOf(r.Disposition, "unadjudicated", "accepted", "rejected", "deferred") || !controlText(r.Reason, 2048, false) || !controlText(r.ProofNote, 2048, false) {
		return false
	}
	if r.Disposition == "unadjudicated" {
		return r.Reason == "" && r.Actor == "" && r.DecidedAt == "" && r.FixSHA == "" && r.ProofNote == "" && r.FixedAt == ""
	}
	if !controlText(r.Reason, 2048, true) || !validID(r.Actor) || !controlTime(r.DecidedAt) {
		return false
	}
	if r.FixSHA == "" {
		return r.ProofNote == "" && r.FixedAt == ""
	}
	return validPullNumber(r.TargetPullNumber) && r.State == "active" && r.Disposition == "accepted" && controlHex(r.FixSHA, 40) && controlText(r.ProofNote, 2048, true) && controlTime(r.FixedAt)
}

func (c *Client) ReviewFindingRoutes(ctx context.Context, number int64, options PageOptions) (ReviewRoutePage, error) {
	if options.Limit == 0 {
		options.Limit = 5
	}
	query, err := reviewPageQuery(options)
	if err != nil || !validPullNumber(number) {
		return ReviewRoutePage{}, validation()
	}
	query.Set("pull_number", strconv.FormatInt(number, 10))
	var value ReviewRoutePage
	if err = c.requestBounded(ctx, http.MethodGet, c.projectPath("reviews", "routes"), query, true, "", nil, http.StatusOK, false, &value, maxReviewListResponse+6*options.Limit*maxRouteEntryTitleBytes, decodeReviewResponse); err != nil {
		return ReviewRoutePage{}, err
	}
	if value.ProjectID != c.identity.ProjectID || value.PullNumber != number || !validReviewPage(value.Items, value.Cursor, value.HasMore, options) {
		return ReviewRoutePage{}, invalidResponse()
	}
	seen := map[string]bool{}
	for _, r := range value.Items {
		source := ValidateReviewEvidenceID(r.SourceEvidenceID) == nil && r.Finding >= 0 && r.Finding < 100 && validPullNumber(r.SourcePullNumber) && r.Title == ""
		if r.Entry {
			source = r.SourceEvidenceID == "" && r.Finding == 0 && (r.SourcePullNumber == 0 || validPullNumber(r.SourcePullNumber)) && controlText(r.Title, maxRouteEntryTitleBytes, true)
		}
		if ValidateReviewRouteID(r.ID) != nil || seen[r.ID] || r.Revision < 1 || !source || r.SourcePullNumber == number || r.TargetPullNumber != number || !oneReviewOf(r.Disposition, "unadjudicated", "accepted", "rejected", "deferred") || r.HasFix && r.Disposition != "accepted" || !controlTime(r.CreatedAt) {
			return ReviewRoutePage{}, invalidResponse()
		}
		seen[r.ID] = true
	}
	return value, nil
}

func (c *Client) DecideReviewFindingRoute(ctx context.Context, key, id string, r ReviewRouteDecisionRequest) (ReviewControlReceipt, error) {
	if ValidateReviewRouteDecisionRequest(r) != nil {
		return ReviewControlReceipt{}, mutationValidation()
	}
	return c.reviewRouteControl(ctx, key, id, "decisions", "adjudicated", r.ExpectedRevision, r)
}
func (c *Client) FixReviewFindingRoute(ctx context.Context, key, id string, r ReviewRouteFixRequest) (ReviewControlReceipt, error) {
	if ValidateReviewRouteFixRequest(r) != nil {
		return ReviewControlReceipt{}, mutationValidation()
	}
	return c.reviewRouteControl(ctx, key, id, "fixes", "fix_recorded", r.ExpectedRevision, r)
}
func (c *Client) reviewRouteControl(ctx context.Context, key, id, suffix, state string, expected int64, r any) (ReviewControlReceipt, error) {
	if !validMutationKey(key) || ValidateReviewRouteID(id) != nil {
		return ReviewControlReceipt{}, mutationValidation()
	}
	var value ReviewControlReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "routes", id, suffix), key, r, http.StatusOK, &value); err != nil {
		return ReviewControlReceipt{}, err
	}
	if value.ID != id || value.State != state || value.Revision != expected+1 {
		return ReviewControlReceipt{}, unknownMutation("invalid_response", "The service returned an invalid route receipt; its outcome is unknown.", http.StatusOK)
	}
	return value, nil
}
