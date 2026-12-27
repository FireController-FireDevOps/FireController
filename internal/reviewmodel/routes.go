package reviewmodel

type ReviewRoute struct {
	Severity         string `json:"severity,omitempty"`
	SeverityReason   string `json:"severity_reason,omitempty"`
	ID               string `json:"id"`
	ProjectID        string `json:"project_id"`
	RepositoryID     int64  `json:"repository_id"`
	SourceEvidenceID string `json:"source_evidence_id"`
	Finding          int64  `json:"finding"`
	SourcePullNumber int64  `json:"source_pull_number"`
	SourceHeadSHA    string `json:"source_head_sha"`
	TargetPullNumber int64  `json:"target_pull_number"`
	State            string `json:"state"`
	Revision         int64  `json:"revision"`
	Disposition      string `json:"disposition"`
	RoutingReason    string `json:"routing_reason"`
	RoutingActorID   string `json:"routing_actor_id"`
	Reason           string `json:"reason"`
	ActorID          string `json:"actor_id"`
	DecidedAt        string `json:"decided_at"`
	FixSHA           string `json:"fix_sha"`
	ProofNote        string `json:"proof_note"`
	FixedAt          string `json:"fixed_at"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

type ReviewRouteEntry struct {
	ID               string `json:"id"`
	ProjectID        string `json:"project_id"`
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	OriginPullNumber int64  `json:"origin_pull_number"`
	TargetPullNumber int64  `json:"target_pull_number"`
	Revision         int64  `json:"revision"`
	Disposition      string `json:"disposition"`
	RoutingReason    string `json:"routing_reason"`
	RoutingActorID   string `json:"routing_actor_id"`
	Reason           string `json:"reason"`
	ActorID          string `json:"actor_id"`
	DecidedAt        string `json:"decided_at"`
	FixSHA           string `json:"fix_sha"`
	ProofNote        string `json:"proof_note"`
	FixedAt          string `json:"fixed_at"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

type ReviewFindingRouteSummary struct {
	ID               string `json:"id"`
	Revision         int64  `json:"revision"`
	SourceEvidenceID string `json:"source_evidence_id"`
	Finding          int64  `json:"finding"`
	SourcePullNumber int64  `json:"source_pull_number"`
	TargetPullNumber int64  `json:"target_pull_number"`
	Disposition      string `json:"disposition"`
	HasFix           bool   `json:"has_fix"`
	CreatedAt        string `json:"created_at"`
	// Entry marks a route entry: it has a title and no source finding.
	Entry bool   `json:"entry,omitempty"`
	Title string `json:"title,omitempty"`
}

type ReviewRoutePage struct {
	ProjectID  string                      `json:"project_id"`
	PullNumber int64                       `json:"pull_number"`
	Items      []ReviewFindingRouteSummary `json:"items"`
	Cursor     string                      `json:"cursor,omitempty"`
	HasMore    bool                        `json:"has_more"`
}

type ReviewRouteReceipt struct {
	ID             string `json:"id"`
	State          string `json:"state"`
	Revision       int64  `json:"revision"`
	SourceRevision int64  `json:"source_revision"`
}
