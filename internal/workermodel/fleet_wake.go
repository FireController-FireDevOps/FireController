// Package workermodel defines worker replies shared by the service and client.
package workermodel

import (
	"strings"
	"unicode/utf8"
)

// FleetWakeWorkerIDBytes follows the core retained-worker identity bound.
// This projection reads retained identities; it does not enroll or authenticate workers.
const FleetWakeWorkerIDBytes = 4096

func ValidFleetWakeWorkerID(value string) bool {
	return value != "" && len(value) <= FleetWakeWorkerIDBytes && utf8.ValidString(value) &&
		strings.IndexFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) < 0
}

// FleetWakeWorkerSelector accepts the exact retained identity in a read-only
// query, retaining the existing route-punctuation guard. Membership is checked
// separately by the service in the authorized project.
func ValidFleetWakeWorkerSelector(value string) bool {
	return ValidFleetWakeWorkerID(value) && value != "." && value != ".." && !strings.ContainsAny(value, "/\\%?#")
}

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
