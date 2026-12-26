package client

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type WakeDigestEntry struct {
	CreatedAt string `json:"created_at"`
	Sender    string `json:"sender"`
	Preview   string `json:"preview"`
	Notices   int    `json:"notices,omitempty"`
}

type WakeInboxDigest struct {
	Pending       int               `json:"pending"`
	OverHour      int               `json:"over_hour"`
	OpenQuestions int               `json:"open_questions,omitempty"`
	Oldest        *WakeDigestEntry  `json:"oldest,omitempty"`
	Repeated      []WakeDigestEntry `json:"repeated,omitempty"`
	Branches      string            `json:"branches,omitempty"`
	// The project's reminder cadence; zero means the built-in default.
	ReminderFirstSeconds int `json:"reminder_first_seconds,omitempty"`
	ReminderEverySeconds int `json:"reminder_every_seconds,omitempty"`
}

// A missing cadence is zero. Bound any supplied cadence before converting it
// to a duration; the current server omits these optional fields.
const maxReminderSeconds = 30 * 24 * 60 * 60

func validReminderSeconds(seconds int) bool {
	return seconds >= 0 && seconds <= maxReminderSeconds
}

// ReminderCadence returns the digest's reminder cadence, or the built-in
// default for a field the server did not send.
func (d WakeInboxDigest) ReminderCadence() (first, every time.Duration) {
	first, every = time.Hour, 4*time.Hour
	if d.ReminderFirstSeconds > 0 && validReminderSeconds(d.ReminderFirstSeconds) {
		first = time.Duration(d.ReminderFirstSeconds) * time.Second
	}
	if d.ReminderEverySeconds > 0 && validReminderSeconds(d.ReminderEverySeconds) {
		every = time.Duration(d.ReminderEverySeconds) * time.Second
	}
	return first, every
}

func wakeDigestPath(parts []string) bool {
	return len(parts) == 7 && parts[4] == "inbox" && parts[6] == "wake-digest"
}

func (c *Client) WakeInboxDigest(ctx context.Context, selectedWorker ...string) (WakeInboxDigest, error) {
	worker, err := c.selectedWorker(selectedWorker)
	if err != nil {
		return WakeInboxDigest{}, err
	}
	var digest WakeInboxDigest
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("inbox", worker, "wake-digest"), nil, true, "", nil, http.StatusOK, false, &digest, 16<<10, decodeResponse); err != nil {
		return WakeInboxDigest{}, err
	}
	if !validReminderSeconds(digest.ReminderFirstSeconds) || !validReminderSeconds(digest.ReminderEverySeconds) || digest.Pending < 0 || digest.OverHour < 0 || digest.OverHour > digest.Pending || digest.OpenQuestions < 0 || digest.OpenQuestions > digest.Pending || len(digest.Repeated) > 3 ||
		(digest.Pending == 0) != (digest.Oldest == nil) || digest.Pending == 0 && (len(digest.Repeated) > 0 || digest.Branches != "") ||
		digest.Branches != "" && (!cleanText(digest.Branches, 4096) || strings.ContainsAny(digest.Branches, "\r\n")) ||
		digest.Oldest != nil && (!validWakeDigestEntry(*digest.Oldest) || digest.Oldest.Notices == 1) {
		return WakeInboxDigest{}, invalidResponse()
	}
	for _, entry := range digest.Repeated {
		if !validWakeDigestEntry(entry) || entry.Notices < 2 {
			return WakeInboxDigest{}, invalidResponse()
		}
	}
	return digest, nil
}

func validWakeDigestEntry(entry WakeDigestEntry) bool {
	return validWakeTime(entry.CreatedAt) && entry.Sender != "" && len(entry.Preview) <= 640 && entry.Notices >= 0
}

func validWakeTime(value string) bool {
	t, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && !t.IsZero()
}

type HostWakeBacklogItem struct {
	WorkerID        string `json:"worker_id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	ClaimGeneration int64  `json:"claim_generation"`
	OldestAt        string `json:"oldest_at"`
	// The project's reminder cadence; zero means the built-in default.
	ReminderFirstSeconds int `json:"reminder_first_seconds,omitempty"`
	ReminderEverySeconds int `json:"reminder_every_seconds,omitempty"`
}

type HostWakeBacklogPage struct {
	Items     []HostWakeBacklogItem `json:"items"`
	NextAfter string                `json:"next_after,omitempty"`
}

func (c *Client) HostWakeBacklog(ctx context.Context, host, after string) (HostWakeBacklogPage, error) {
	if !wakeToken(host, 253) || after != "" && !validID(after) {
		return HostWakeBacklogPage{}, validation()
	}
	query := url.Values{"host": {host}}
	if after != "" {
		query.Set("after", after)
	}
	var page HostWakeBacklogPage
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "backlog"), query, true, "", nil, http.StatusOK, false, &page, 96<<10, decodeResponse); err != nil {
		return HostWakeBacklogPage{}, err
	}
	last := after
	for _, item := range page.Items {
		if !c.validHostWakeClaim(host, HostWakeClaim{WorkerID: item.WorkerID, Kind: item.Kind, Target: item.Target, ClaimGeneration: item.ClaimGeneration}) ||
			!validWakeTime(item.OldestAt) || !validReminderSeconds(item.ReminderFirstSeconds) ||
			!validReminderSeconds(item.ReminderEverySeconds) || item.WorkerID <= last {
			return HostWakeBacklogPage{}, invalidResponse()
		}
		last = item.WorkerID
	}
	if page.Items == nil || len(page.Items) > 100 || page.NextAfter != "" && (!validID(page.NextAfter) || page.NextAfter <= after || page.NextAfter < last) {
		return HostWakeBacklogPage{}, invalidResponse()
	}
	return page, nil
}
