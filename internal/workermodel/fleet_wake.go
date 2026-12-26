// Package workermodel defines worker replies shared by the service and client.
package workermodel

type FleetWakeReportItem struct {
	WorkerID         string   `json:"worker_id"`
	WorkerName       string   `json:"worker_name"`
	Cause            string   `json:"cause"`
	Source           string   `json:"source"`
	SourceWorkerID   string   `json:"source_worker_id"`
	RelatedKind      string   `json:"related_kind"`
	RelatedID        string   `json:"related_id"`
	SampleResourceID string   `json:"sample_resource_id"`
	Count            int64    `json:"count"`
	FirstAt          string   `json:"first_at"`
	LastAt           string   `json:"last_at"`
	Configured       bool     `json:"configured"`
	Kind             string   `json:"kind"`
	Host             string   `json:"host"`
	Target           string   `json:"target"`
	Paused           bool     `json:"paused"`
	Retired          bool     `json:"retired"`
	Flags            []string `json:"flags"`
	AttemptedCount   *int64   `json:"attempted_count"`
	DeliveredCount   *int64   `json:"delivered_count"`
	NextFireAt       *string  `json:"next_fire_at"`
}

type FleetWakeReport struct {
	Projection    string                `json:"projection,omitempty"`
	ProjectID     string                `json:"project_id"`
	Since         string                `json:"since"`
	Until         string                `json:"until"`
	Items         []FleetWakeReportItem `json:"items"`
	Omitted       int                   `json:"omitted"`
	EventsScanned int                   `json:"events_scanned"`
	// Nil means suffix overflow cannot be disclosed to this projection.
	ScanLimited *bool    `json:"scan_limited"`
	Coverage    []string `json:"coverage"`
}
