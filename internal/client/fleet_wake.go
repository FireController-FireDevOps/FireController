package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

// FleetWakeReportOptions selects one bounded retained-source report. Zero
// values use the service defaults: 24 hours and 50 rows.
type FleetWakeReportOptions struct {
	Hours    int    `json:"hours,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	WorkerID string `json:"worker_id,omitempty"`
}

type FleetWakeReportItem = workermodel.FleetWakeReportItem

type FleetWakeReport = workermodel.FleetWakeReport

// A report can carry 100 rows with two retained worker IDs per row. Each
// 4096-byte ID may expand sixfold in JSON, in addition to the other evidence.
// Keep this read's larger bound separate from ordinary service responses.
const fleetWakeReportResponseBytes = 8 << 20

// ValidateFleetWakeReportOptions validates without reading a profile or service.
func ValidateFleetWakeReportOptions(o FleetWakeReportOptions) error {
	if o.Hours < 0 || o.Hours > 168 || o.Limit < 0 || o.Limit > 100 || o.WorkerID != "" && !workermodel.ValidFleetWakeWorkerSelector(o.WorkerID) {
		return validation()
	}
	return nil
}

// matchesProjectReceipt preserves connector/exact identity; only saved local
// profiles may resolve a stable handle through an independently authorized read.
func (c *Client) matchesProjectReceipt(ctx context.Context, id string) (bool, error) {
	expected := c.identity.ProjectID
	if id == expected {
		return true, nil
	}
	if c.credentialFile == "" || !handlePattern.MatchString(expected) || !cleanText(id, 128) ||
		id == "." || id == ".." || strings.ContainsAny(id, `\%?#`) || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return false, nil
	}
	var project ProjectSummary
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath(), nil, true, "", nil, http.StatusOK, false, &project, 8<<10, decodeResponse); err != nil {
		return false, err
	}
	return project.ID == id && project.Handle == expected, nil
}

// FleetWakeReport reads retained project evidence once. Attention event counts
// do not establish that a host or connector attempted or delivered a wake.
func (c *Client) FleetWakeReport(ctx context.Context, options FleetWakeReportOptions) (FleetWakeReport, error) {
	if ValidateFleetWakeReportOptions(options) != nil {
		return FleetWakeReport{}, validation()
	}
	query := url.Values{}
	if options.Hours != 0 {
		query.Set("hours", strconv.Itoa(options.Hours))
	}
	if options.Limit != 0 {
		query.Set("limit", strconv.Itoa(options.Limit))
	}
	if options.WorkerID != "" {
		query.Set("worker_id", options.WorkerID)
	}
	var result FleetWakeReport
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "report"), query, true, "", nil, http.StatusOK, false, &result, fleetWakeReportResponseBytes, decodeFleetWakeReport); err != nil {
		return FleetWakeReport{}, err
	}
	if !validFleetWakeReport(result, options) {
		return FleetWakeReport{}, invalidResponse()
	}
	matches, err := c.matchesProjectReceipt(ctx, result.ProjectID)
	if err != nil {
		return FleetWakeReport{}, err
	}
	if !matches {
		return FleetWakeReport{}, invalidResponse()
	}
	return result, nil
}

// Unknown attempt/delivery counts, helper-local timing and the reader's scan limit
// are explicit nulls. Normalize only those fields for the required-shape check, then
// decode the original evidence so null never becomes a fabricated zero.
func decodeFleetWakeReport(data []byte, dst any) error {
	var original FleetWakeReport
	if err := strictjson.Decode(data, &original); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return strictjson.ErrSyntax
	}
	if bytes.Equal(bytes.TrimSpace(fields["scan_limited"]), []byte("null")) {
		fields["scan_limited"] = json.RawMessage("false")
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(fields["items"], &items) != nil {
		return strictjson.ErrSyntax
	}
	for _, item := range items {
		for name, substitute := range map[string]string{"attempted_count": "0", "delivered_count": "0", "next_fire_at": `""`} {
			if bytes.Equal(bytes.TrimSpace(item[name]), []byte("null")) {
				item[name] = json.RawMessage(substitute)
			}
		}
	}
	var err error
	fields["items"], err = json.Marshal(items)
	if err != nil {
		return err
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	var shape FleetWakeReport
	if err := decodeResponse(normalized, &shape); err != nil {
		return err
	}
	value, ok := dst.(*FleetWakeReport)
	if !ok {
		return strictjson.ErrSyntax
	}
	*value = original
	return nil
}

func validFleetWakeReport(v FleetWakeReport, o FleetWakeReportOptions) bool {
	if v.Projection != "" && v.Projection != "project_read" {
		return false
	}
	projectRead := v.Projection == "project_read"
	if !projectRead && v.ScanLimited == nil || projectRead && v.ScanLimited != nil && !*v.ScanLimited {
		return false
	}
	since, a := activityTime(v.Since)
	until, b := activityTime(v.Until)
	hours, limit := o.Hours, o.Limit
	if hours == 0 {
		hours = 24
	}
	if limit == 0 {
		limit = 50
	}
	if !a || !b || until.Sub(since) != time.Duration(hours)*time.Hour || until.After(time.Now().Add(5*time.Second)) || v.Items == nil || len(v.Items) > limit || v.Omitted < 0 || v.Omitted > 20000 || v.EventsScanned < 0 || v.EventsScanned > 10000 || v.Coverage == nil || len(v.Coverage) < 1 || len(v.Coverage) > 16 {
		return false
	}
	for _, detail := range v.Coverage {
		if detail == "" || len(detail) > 1024 {
			return false
		}
	}
	var previousCount int64 = 10001
	var total int64
	for _, item := range v.Items {
		if !workermodel.ValidFleetWakeWorkerID(item.WorkerID) || o.WorkerID != "" && item.WorkerID != o.WorkerID || len(item.WorkerName) > 240 || len(item.Source) > 128 || item.SourceWorkerID != "" && !workermodel.ValidFleetWakeWorkerID(item.SourceWorkerID) || !validFleetWakeRelated(item.RelatedKind, item.RelatedID) || item.SampleResourceID != "" && !validID(item.SampleResourceID) || item.Count < 0 || item.Count > 10000 || item.Count > previousCount || item.Flags == nil || len(item.Flags) > 16 {
			return false
		}
		previousCount = item.Count
		total += item.Count
		if total > int64(v.EventsScanned) {
			return false
		}
		if item.Cause != "wake_location" && item.Cause != "message.sent" && item.Cause != "job.ready" {
			return false
		}
		if item.Cause == "wake_location" {
			if item.Count != 0 || item.FirstAt != "" || item.LastAt != "" {
				return false
			}
		} else {
			first, firstOK := fleetWakeEventTime(item.FirstAt)
			last, lastOK := fleetWakeEventTime(item.LastAt)
			if item.Count < 1 || !firstOK || !lastOK || first.Before(since) || last.After(until) || first.After(last) {
				return false
			}
		}
		if projectRead {
			if item.Cause == "message.sent" || item.Source != item.Cause ||
				item.SourceWorkerID != "" || item.SampleResourceID != "" ||
				item.RelatedKind != "" && (item.Cause != "job.ready" || item.RelatedKind != "job" || item.RelatedID == "") ||
				item.RelatedKind == "" && item.RelatedID != "" ||
				item.Kind != "" || item.Host != "" || item.Target != "" {
				return false
			}
		} else if item.Configured {
			// This is retained maintenance evidence, not enrollment or host
			// delivery authority. Historical Codex targets may begin with "-".
			switch item.Kind {
			case "codex":
				if !wakeToken(item.Host, 253) || !wakeToken(item.Target, 200) {
					return false
				}
			case "claude", "routine":
				// The retained schema accepts these historical kinds. Their
				// coordinates are informational, not Codex delivery targets.
			default:
				return false
			}
		} else if item.Kind != "" || item.Host != "" || item.Target != "" {
			return false
		}
		for _, flag := range item.Flags {
			if projectRead {
				switch flag {
				case "no_active_assigned_jobs_now", "job_missing_now", "job_parked_now", "job_blocked_now", "job_completed_now", "job_reassigned_now":
				default:
					return false
				}
			}
			if flag == "" || len(flag) > 128 {
				return false
			}
		}
		if item.AttemptedCount != nil || item.DeliveredCount != nil || item.NextFireAt != nil {
			return false
		}
	}
	return true
}

// Event producers use both RFC3339Nano and the fixed nine-digit UTC receipt
// timestamp. Accept those exact stored forms without rewriting the evidence.
func fleetWakeEventTime(value string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, value)
	return at, err == nil && (value == at.UTC().Format(time.RFC3339Nano) || value == at.UTC().Format("2006-01-02T15:04:05.000000000Z"))
}

func validFleetWakeRelated(kind, id string) bool {
	if len(kind) > 64 {
		return false
	}
	if kind == "branch" {
		return id != "" && len(id) <= 200 && utf8.ValidString(id) && strings.IndexFunc(id, unicode.IsControl) < 0
	}
	if kind == "pull" {
		n, err := strconv.ParseInt(id, 10, 64)
		return err == nil && validPullNumber(n) && strconv.FormatInt(n, 10) == id
	}
	switch kind {
	case "":
		return id == ""
	case "job", "operation", "evidence", "health_issue":
		return validID(id)
	default:
		return false
	}
}
