package mcpadapter

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// Remote MCP events follow ChatGPT's MCP Events contract (draft
// experimental-ext-triggers-events): the server advertises `events`, lists one
// event, and delivers it as a Standard Webhooks signed POST to the callback
// URL given in events/subscribe. See docs/remote-mcp.md#events.

const (
	attentionEvent            = "worker.attention"
	eventDefaultTTL           = 7 * 24 * time.Hour
	eventMaxTTL               = 30 * 24 * time.Hour
	eventMinTTL               = time.Hour
	eventPausedRecheck        = time.Minute
	eventVerificationTTL      = 24 * time.Hour
	eventVerificationLimit    = 1024
	eventRotationOverlap      = 24 * time.Hour
	eventDeliveryTimeout      = 10 * time.Second
	eventPageLimit            = 100
	eventSuppressedMaxRereads = 3
	eventIDsInPayload         = 10
)

// Burst timing matches the local wake helper; tests shorten it.
var (
	eventIdleRecheck = time.Minute
	eventSettle      = 20 * time.Second
	eventSettleCap   = 60 * time.Second
	eventMinInterval = 2 * time.Minute
)

var eventRetryDelays = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}

// Tests deliver to a loopback TLS receiver.
var (
	allowPrivateEventCallbacks = false
	eventCallbackRoots         *x509.CertPool
)

var attentionEventDefinition = map[string]any{
	"name":        attentionEvent,
	"description": "FireController inbox activity, pending inbox reminders, and assigned jobs becoming ready to start for one of this connector's workers. A burst arrives as one event. Read the messages with inbox_list and the jobs with jobs_assigned, passing the event's project and worker_id as as_worker.",
	"delivery":    []string{"webhook"},
	"inputSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project":   map[string]any{"type": "string", "description": "Project handle or ID from connector_projects."},
			"worker_id": map[string]any{"type": "string", "description": "Worker to watch; required when the connector acts as several workers in the project."},
		},
		"required":             []string{"project"},
		"additionalProperties": false,
	},
	"payloadSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project":     map[string]any{"type": "string"},
			"project_id":  map[string]any{"type": "string"},
			"worker_id":   map[string]any{"type": "string"},
			"messages":    map[string]any{"type": "integer"},
			"jobs_ready":  map[string]any{"type": "integer"},
			"message_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"job_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"summary":     map[string]any{"type": "string"},
		},
		"required":             []string{"project", "project_id", "worker_id", "messages", "jobs_ready", "message_ids", "job_ids", "summary"},
		"additionalProperties": false,
	},
}

type rpcError struct {
	code    int
	message string
	data    any
}

func (e *rpcError) Error() string { return e.message }

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, failure *rpcError) {
	response := map[string]any{"jsonrpc": "2.0", "id": id}
	if failure != nil {
		body := map[string]any{"code": failure.code, "message": failure.message}
		if failure.data != nil {
			body["data"] = failure.data
		}
		response["error"] = body
	} else {
		response["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(response)
}

func invalidEventParams(message string) *rpcError { return &rpcError{code: -32602, message: message} }

type eventSubscribeParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Delivery  struct {
		Mode   string `json:"mode"`
		URL    string `json:"url"`
		Secret string `json:"secret"`
	} `json:"delivery"`
	Cursor json.RawMessage `json:"cursor"`
	TTLMs  json.RawMessage `json:"ttlMs"`
}

type attentionArguments struct {
	Project  string `json:"project"`
	WorkerID string `json:"worker_id"`
}

// serveEvents answers events/list, events/subscribe and events/unsubscribe.
func (d *eventDispatcher) serveEvents(w http.ResponseWriter, ctx context.Context, method string, body []byte, token string) {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.ID) == 0 {
		core.WriteError(w, core.Fail("validation_failed", "Events methods are requests with an id.", http.StatusBadRequest))
		return
	}
	var result any
	var failure *rpcError
	switch method {
	case "events/list":
		result = map[string]any{"events": []any{attentionEventDefinition}}
	case "events/subscribe":
		result, failure = d.subscribe(ctx, envelope.Params, token)
	case "events/unsubscribe":
		result, failure = d.unsubscribe(ctx, envelope.Params, token)
	}
	writeRPC(w, envelope.ID, result, failure)
}

func decodeSubscribeParams(raw json.RawMessage) (eventSubscribeParams, attentionArguments, *rpcError) {
	var params eventSubscribeParams
	if len(raw) == 0 || json.Unmarshal(raw, &params) != nil {
		return params, attentionArguments{}, invalidEventParams("Send name, arguments and delivery.")
	}
	if params.Name != attentionEvent {
		return params, attentionArguments{}, invalidEventParams("Unknown event; see events/list.")
	}
	var args attentionArguments
	decoder := json.NewDecoder(bytes.NewReader(params.Arguments))
	decoder.DisallowUnknownFields()
	if len(params.Arguments) == 0 || decoder.Decode(&args) != nil || args.Project == "" || len(args.Project) > 128 || len(args.WorkerID) > 128 {
		return params, args, invalidEventParams("Arguments take project and optional worker_id.")
	}
	if params.Delivery.Mode != "webhook" || !validCallbackURL(params.Delivery.URL) {
		return params, args, invalidEventParams("Delivery needs mode webhook and an HTTPS callback URL without credentials or fragment.")
	}
	return params, args, nil
}

func validCallbackURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 2048 && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "" && !strings.Contains(raw, "#")
}

func webhookKey(secret string) ([]byte, bool) {
	encoded, ok := strings.CutPrefix(secret, "whsec_")
	if !ok {
		return nil, false
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	return key, err == nil && len(key) >= 24 && len(key) <= 64
}

func subscriptionID(target core.ConnectorEventTarget, callback string) string {
	canonical, _ := json.Marshal(map[string]string{"project": target.ProjectID, "worker_id": target.WorkerID})
	sum := sha256.Sum256([]byte(target.CredentialID + "\x00" + callback + "\x00" + attentionEvent + "\x00" + string(canonical)))
	return "sub_" + hex.EncodeToString(sum[:16])
}

func eventTargetFailure(err error) *rpcError {
	var failure *core.Error
	if errors.As(err, &failure) && failure.Status < 500 {
		return &rpcError{code: -32602, message: failure.Message}
	}
	return &rpcError{code: -32603, message: "The subscription could not be stored; retry later."}
}

func (d *eventDispatcher) subscribe(ctx context.Context, raw json.RawMessage, token string) (any, *rpcError) {
	params, args, failure := decodeSubscribeParams(raw)
	if failure != nil {
		return nil, failure
	}
	if _, ok := webhookKey(params.Delivery.Secret); !ok {
		return nil, invalidEventParams("The delivery secret must be whsec_ followed by a base64 key of 24 to 64 bytes.")
	}
	ttl := eventDefaultTTL
	if len(params.TTLMs) != 0 {
		if string(params.TTLMs) == "null" {
			ttl = eventMaxTTL
		} else if ms, err := strconv.ParseInt(string(params.TTLMs), 10, 64); err == nil && ms > 0 {
			ttl = min(max(time.Duration(ms)*time.Millisecond, eventMinTTL), eventMaxTTL)
		} else {
			return nil, invalidEventParams("ttlMs is a positive number of milliseconds or null.")
		}
	}
	target, err := d.store.ConnectorEventTarget(ctx, token, args.Project, args.WorkerID)
	if err != nil {
		return nil, eventTargetFailure(err)
	}
	id := subscriptionID(target, params.Delivery.URL)
	if err := d.store.CheckConnectorEventCapacity(ctx, target.CredentialID, id); err != nil {
		return nil, eventTargetFailure(err)
	}
	if err := d.verify(ctx, target.CredentialID, params.Delivery.URL, params.Delivery.Secret, id); err != nil {
		return nil, &rpcError{code: -32015, message: "The callback endpoint failed verification.", data: map[string]string{"reason": err.Error()}}
	}
	expires := time.Now().Add(ttl).UTC()
	saved, err := d.store.SaveConnectorEventSubscription(ctx, core.ConnectorEventSubscription{
		ID: id, CredentialID: target.CredentialID, PrincipalID: target.PrincipalID, ProjectID: target.ProjectID, WorkerID: target.WorkerID,
		Name: attentionEvent, Arguments: string(params.Arguments), CallbackURL: params.Delivery.URL, Secret: params.Delivery.Secret, ExpiresAt: expires,
	})
	if err != nil {
		return nil, eventTargetFailure(err)
	}
	d.ensure(saved.ID)
	return map[string]any{"id": saved.ID, "refreshBefore": expires.Format(time.RFC3339), "cursor": nil, "truncated": false}, nil
}

func (d *eventDispatcher) unsubscribe(ctx context.Context, raw json.RawMessage, token string) (any, *rpcError) {
	params, args, failure := decodeSubscribeParams(raw)
	if failure != nil {
		return nil, failure
	}
	target, err := d.store.ConnectorEventTarget(ctx, token, args.Project, args.WorkerID)
	if err != nil {
		// The dispatcher drops subscriptions without access. Ambiguity
		// and storage failures can leave an active subscription in place.
		var denied *core.Error
		if errors.As(err, &denied) {
			switch denied.Status {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
				return map[string]any{}, nil
			}
		}
		return nil, eventTargetFailure(err)
	}
	id := subscriptionID(target, params.Delivery.URL)
	if err := d.store.DeleteConnectorEventSubscription(ctx, target.CredentialID, id); err != nil {
		return nil, eventTargetFailure(err)
	}
	d.stop(id)
	return map[string]any{}, nil
}

// eventDispatcher owns one delivery loop per stored subscription.
type eventDispatcher struct {
	store    *core.Store
	lifetime context.Context
	client   *http.Client
	now      func() time.Time
	// wakeResult is RemoteConfig.WakeResult, or nil.
	wakeResult func(ctx context.Context, project, worker, detail string) error

	mu       sync.Mutex
	running  map[string]context.CancelFunc
	verified map[string]time.Time
}

func newEventDispatcher(lifetime context.Context, store *core.Store, wakeResult func(ctx context.Context, project, worker, detail string) error) *eventDispatcher {
	return &eventDispatcher{store: store, lifetime: lifetime, client: newCallbackClient(), now: time.Now, wakeResult: wakeResult,
		running: map[string]context.CancelFunc{}, verified: map[string]time.Time{}}
}

// start resumes delivery for every stored subscription, and keeps checking so
// a failed read or a loop that stopped early never silences a connector until
// the next restart.
func (d *eventDispatcher) start() {
	go resumeEventSubscriptions(d.lifetime, eventPausedRecheck, d.store.ConnectorEventSubscriptions, d.ensure)
}

func resumeEventSubscriptions(ctx context.Context, every time.Duration, list func(context.Context) ([]core.ConnectorEventSubscription, error), ensure func(string)) {
	for ctx.Err() == nil {
		subs, err := list(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("mcp_events_load_failed", "error", err)
		}
		for _, sub := range subs {
			ensure(sub.ID)
		}
		if !sleepCtx(ctx, every) {
			return
		}
	}
}

func (d *eventDispatcher) ensure(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.running[id]; ok || d.lifetime.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(d.lifetime)
	d.running[id] = cancel
	go func() {
		defer func() {
			d.mu.Lock()
			delete(d.running, id)
			d.mu.Unlock()
			cancel()
		}()
		d.run(ctx, id)
	}()
}

func (d *eventDispatcher) stop(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cancel, ok := d.running[id]; ok {
		cancel()
	}
}

func sleepCtx(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// advanceSuppressedAttentionPage commits the inspected head before deciding
// whether another immediate scan is worth doing. A full page may have hidden
// later attention. Bound immediate scans so this never replaces the idle wait
// for an arbitrarily long run of suppressed events.
func advanceSuppressedAttentionPage(rereads *int, inspected int, after, head int64, advance func(int64) error, wait func()) {
	if head > after {
		if err := advance(head); err == nil && inspected == eventPageLimit && *rereads < eventSuppressedMaxRereads {
			*rereads += 1
			return
		}
	}
	*rereads = 0
	wait()
}

// run waits for attention, coalesces a burst like the local wake helper
// (20 s of quiet, at most 60 s, deliveries at least 2 minutes apart) and
// delivers one event per burst.
func (d *eventDispatcher) run(ctx context.Context, id string) {
	sub, ok, err := d.store.ConnectorEventSubscriptionByID(ctx, id)
	if err != nil || !ok {
		return
	}
	hints, release, err := d.store.WatchConnectorWorker(sub.PrincipalID, sub.ProjectID, sub.WorkerID)
	for err != nil {
		if !sleepCtx(ctx, eventPausedRecheck) {
			return
		}
		hints, release, err = d.store.WatchConnectorWorker(sub.PrincipalID, sub.ProjectID, sub.WorkerID)
	}
	defer release()
	watched := sub
	defer func() {
		// A subscription that ended can no longer succeed and clear its own
		// alert. A shutdown keeps it.
		if d.lifetime.Err() == nil {
			if _, ok, err := d.store.ConnectorEventSubscriptionByID(d.lifetime, id); err == nil && !ok {
				d.reportWake(watched, "")
			}
		}
	}()
	var first, last time.Time
	var suppressedRereads int
	lastDelivery := sub.LastReminderAt
	for ctx.Err() == nil {
		sub, ok, err = d.store.ConnectorEventSubscriptionByID(ctx, id)
		if err != nil {
			if !sleepCtx(ctx, 30*time.Second) {
				return
			}
			continue
		}
		if !ok {
			return
		}
		if !sub.ExpiresAt.IsZero() && d.now().After(sub.ExpiresAt) {
			_ = d.store.DeleteConnectorEventSubscription(ctx, sub.CredentialID, sub.ID)
			return
		}
		items, head, paused, err := d.store.ConnectorWorkerAttention(ctx, sub, eventPageLimit)
		if errors.Is(err, core.ErrConnectorEventAccess) {
			slog.Info("mcp_events_subscription_dropped", "subscription", sub.ID, "reason", "access_revoked")
			_ = d.store.DeleteConnectorEventSubscription(ctx, sub.CredentialID, sub.ID)
			return
		}
		if err != nil {
			if !sleepCtx(ctx, 30*time.Second) {
				return
			}
			continue
		}
		page := representedAttentionPage(items, sub.WorkerID)
		now := d.now()
		var digest inbox.WakeSummary
		if !paused {
			digest, err = inbox.ReadConnectorWakeSummary(ctx, d.store.DB(), sub.ProjectID, sub.WorkerID, now)
			if err != nil {
				if !sleepCtx(ctx, 30*time.Second) {
					return
				}
				continue
			}
		}
		firstReminder, reminderEvery := inbox.ReminderCadenceDB(ctx, d.store.DB(), sub.ProjectID)
		reminder := inbox.WakeReminderDue(now, digest.Oldest, sub.LastReminderAt, firstReminder, reminderEvery)
		if len(page.items) == 0 && !reminder {
			first = time.Time{}
			advanceSuppressedAttentionPage(&suppressedRereads, len(items), sub.After, head, func(position int64) error {
				return d.store.AdvanceConnectorEventSubscription(ctx, sub.ID, position, time.Time{})
			}, func() {
				select {
				case <-ctx.Done():
				case <-hints:
				case <-time.After(eventIdleRecheck):
				}
			})
			continue
		}
		suppressedRereads = 0
		if first.IsZero() {
			first, last = now, now
		}
		due := last.Add(eventSettle)
		if capAt := first.Add(eventSettleCap); capAt.Before(due) {
			due = capAt
		}
		if next := lastDelivery.Add(eventMinInterval); next.After(due) {
			due = next
		}
		if paused {
			due = now.Add(eventPausedRecheck)
		}
		if wait := due.Sub(now); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-hints:
				last = d.now()
			case <-time.After(wait):
			}
			continue
		}
		if !d.deliver(ctx, sub, page, digest, eventRetryDelays) {
			return
		}
		first, lastDelivery = time.Time{}, d.now()
		var remindedAt time.Time
		if reminder {
			remindedAt = lastDelivery
		}
		if !recordDeliveredPage(ctx, func() error {
			return d.store.AdvanceConnectorEventSubscription(ctx, sub.ID, head, remindedAt)
		}, sleepCtx) {
			if ctx.Err() == nil {
				slog.Warn("mcp_events_position_unconfirmed", "subscription", sub.ID)
			}
			return
		}
	}
}

// Another arrival can change the next batch and its event ID. Retry the
// idempotent position write first, without sending the callback again.
func recordDeliveredPage(ctx context.Context, advance func() error, sleep func(context.Context, time.Duration) bool) bool {
	for _, delay := range [...]time.Duration{time.Second, 5 * time.Second, 30 * time.Second} {
		if advance() == nil {
			return true
		}
		if !sleep(ctx, delay) {
			return false
		}
	}
	return advance() == nil
}

// The storage page may be full even when self-authored activity makes the
// represented batch smaller. Keep the count and conservative page hint separate.
type attentionDeliveryPage struct {
	items []core.ConnectorAttention
	full  bool
}

func representedAttentionPage(inspected []core.ConnectorAttention, worker string) attentionDeliveryPage {
	page := attentionDeliveryPage{items: inspected[:0:0], full: len(inspected) == eventPageLimit}
	for _, item := range inspected {
		if item.Sender != worker {
			page.items = append(page.items, item)
		}
	}
	return page
}

func (d *eventDispatcher) attentionPayload(ctx context.Context, sub core.ConnectorEventSubscription, page attentionDeliveryPage, digest inbox.WakeSummary) map[string]any {
	project, err := d.store.ProjectHandle(ctx, sub.ProjectID)
	if err != nil || project == "" {
		project = sub.ProjectID
	}
	return attentionPagePayload(project, sub.ProjectID, sub.WorkerID, page, digest, d.now)
}

func attentionPagePayload(project, projectID, worker string, page attentionDeliveryPage, digest inbox.WakeSummary, now func() time.Time) map[string]any {
	messageIDs, jobIDs := []string{}, []string{}
	messages, jobs := 0, 0
	for _, item := range page.items {
		if item.Kind == "message" {
			messages++
			if len(messageIDs) < eventIDsInPayload {
				messageIDs = append(messageIDs, item.ID)
			}
		} else {
			jobs++
			if len(jobIDs) < eventIDsInPayload && !containsString(jobIDs, item.ID) {
				jobIDs = append(jobIDs, item.ID)
			}
		}
	}
	inboxSummary := fmt.Sprintf("%d pending, %d over 1h", digest.Pending, digest.OverHour)
	if digest.OpenQuestions == 1 {
		inboxSummary += ", 1 open question"
	} else if digest.OpenQuestions > 1 {
		inboxSummary += fmt.Sprintf(", %d open questions", digest.OpenQuestions)
	}
	if !digest.Oldest.IsZero() {
		age := max(now().Sub(digest.Oldest), 0)
		if age >= time.Hour {
			inboxSummary += fmt.Sprintf(", oldest %dh", age/time.Hour)
		} else {
			inboxSummary += fmt.Sprintf(", oldest %dm", age/time.Minute)
		}
	}
	summary := attentionDisplaySummary(inboxSummary, project, worker, messages, jobs, page.full)
	if digest.OpenQuestions > 0 {
		summary += " Answer open questions or close them as obsolete with a reason."
	}
	return map[string]any{"project": project, "project_id": projectID, "worker_id": worker, "messages": messages, "jobs_ready": jobs,
		"message_ids": messageIDs, "job_ids": jobIDs, "summary": summary}
}

func attentionDisplaySummary(inboxSummary, project, worker string, messages, readinessUpdates int, pageFull bool) string {
	messageLabel, readinessLabel := "messages", "updates"
	if messages == 1 {
		messageLabel = "message"
	}
	if readinessUpdates == 1 {
		readinessLabel = "update"
	}
	summary := fmt.Sprintf("FireController: %s. %d new %s and %d job readiness %s.", inboxSummary, messages, messageLabel, readinessUpdates, readinessLabel)
	if pageFull {
		summary += " More activity may be pending."
	}
	return summary + fmt.Sprintf(" Read them with inbox_list and jobs_assigned (project %s, as_worker %s).", project, worker)
}

func containsString(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func (d *eventDispatcher) reportWake(sub core.ConnectorEventSubscription, detail string) {
	if d.wakeResult == nil {
		return
	}
	if err := d.wakeResult(d.lifetime, sub.ProjectID, sub.WorkerID, detail); err != nil && d.lifetime.Err() == nil {
		slog.Warn("mcp_events_wake_report_failed", "subscription", sub.ID, "error", err)
	}
}

// deliver posts one event, retrying with the same eventId. It reports false
// to stop without advancing the cursor. Stored subscriptions resume on the next scan.
func (d *eventDispatcher) deliver(ctx context.Context, sub core.ConnectorEventSubscription, page attentionDeliveryPage, digest inbox.WakeSummary, delays []time.Duration) bool {
	items := page.items
	eventID := "evt_" + strings.TrimPrefix(sub.ID, "sub_") + "_"
	if len(items) > 0 {
		eventID += strconv.FormatInt(items[len(items)-1].Sequence, 10)
	} else {
		// The due boundary is stable until delivery is recorded, including
		// across an ambiguous callback response followed by a restart.
		boundary := maxTimeForReminder(digest.Oldest, sub.LastReminderAt)
		eventID += "inbox_" + strconv.FormatInt(boundary.UnixNano(), 10)
	}
	body, _ := json.Marshal(map[string]any{"eventId": eventID, "name": attentionEvent, "timestamp": d.now().UTC().Format(time.RFC3339),
		"data": d.attentionPayload(ctx, sub, page, digest), "cursor": nil})
	for attempt := 0; ; attempt++ {
		status, err := d.post(ctx, sub, eventID, body)
		switch {
		case err == nil && status/100 == 2:
			slog.Info("mcp_events_delivered", "subscription", sub.ID, "event", eventID)
			d.reportWake(sub, "")
			return true
		case status == http.StatusGone:
			logCallbackGoneDrop(slog.Default(), sub.ID, d.store.DeleteConnectorEventSubscription(ctx, sub.CredentialID, sub.ID))
			return false
		case status == http.StatusRequestEntityTooLarge || attempt >= len(delays):
			slog.Warn("mcp_events_delivery_failed", "subscription", sub.ID, "event", eventID, "status", status, "failure_class", callbackFailureClass(err))
			d.reportWake(sub, fmt.Sprintf("The hosted chat's callback did not accept a wake (status %d, %s). Its messages wait unread until it is reached or subscribes again.", status, callbackFailureClass(err)))
			return true
		}
		if !sleepCtx(ctx, delays[attempt]) {
			return false
		}
		// A backoff can last fifteen minutes. Never reuse stale authority,
		// a rotated secret or a page from an earlier subscription.
		current, ok, err := d.store.ConnectorEventSubscriptionByID(ctx, sub.ID)
		if err != nil || !ok || current.After != sub.After || !current.LastReminderAt.Equal(sub.LastReminderAt) ||
			!current.ExpiresAt.IsZero() && !d.now().Before(current.ExpiresAt) {
			return false
		}
		if _, _, paused, err := d.store.ConnectorWorkerAttention(ctx, current, 0); err != nil || paused {
			return false
		}
		sub = current
	}
}

// Report the terminal callback response separately from its local cleanup result.
func logCallbackGoneDrop(logger *slog.Logger, subscription string, err error) {
	if err != nil {
		logger.Warn("mcp_events_subscription_drop_unconfirmed", "subscription", subscription, "reason", "gone")
		return
	}
	logger.Info("mcp_events_subscription_dropped", "subscription", subscription, "reason", "gone")
}

func maxTimeForReminder(oldest, last time.Time) time.Time {
	if oldest.After(last) {
		return oldest
	}
	return last
}

func callbackFailureClass(err error) string {
	switch {
	case err == nil:
		return "http_status"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "transport"
	}
}

func signWebhook(secrets []string, id string, timestamp int64, body []byte) string {
	var signatures []string
	for _, secret := range secrets {
		key, ok := webhookKey(secret)
		if !ok {
			continue
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + strconv.FormatInt(timestamp, 10) + "."))
		mac.Write(body)
		signatures = append(signatures, "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	return strings.Join(signatures, " ")
}

func (d *eventDispatcher) signingSecrets(sub core.ConnectorEventSubscription) []string {
	secrets := []string{sub.Secret}
	if sub.PreviousSecret != "" && d.now().Before(sub.RotatedAt.Add(eventRotationOverlap)) {
		secrets = append(secrets, sub.PreviousSecret)
	}
	return secrets
}

func (d *eventDispatcher) post(ctx context.Context, sub core.ConnectorEventSubscription, id string, body []byte) (int, error) {
	return d.send(ctx, sub.CallbackURL, d.signingSecrets(sub), sub.ID, id, body, nil)
}

func (d *eventDispatcher) send(ctx context.Context, callback string, secrets []string, subscription, id string, body []byte, response *[]byte) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, eventDeliveryTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, callback, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	timestamp := d.now().Unix()
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("webhook-id", id)
	request.Header.Set("webhook-timestamp", strconv.FormatInt(timestamp, 10))
	request.Header.Set("webhook-signature", signWebhook(secrets, id, timestamp, body))
	request.Header.Set("X-MCP-Subscription-Id", subscription)
	result, err := d.client.Do(request)
	if err != nil {
		return 0, err
	}
	return eventCallbackResponse(result, response)
}

func eventCallbackResponse(result *http.Response, response *[]byte) (int, error) {
	defer result.Body.Close()
	if response == nil {
		// Ordinary delivery is acknowledged by status alone. Only the
		// verification protocol needs the challenge response body.
		return result.StatusCode, nil
	}
	data, err := io.ReadAll(io.LimitReader(result.Body, 64<<10))
	*response = data
	return result.StatusCode, err
}

// verify proves the callback endpoint holds the secret before any event,
// caching success per credential, callback URL and effective signing key.
func (d *eventDispatcher) verify(ctx context.Context, credential, callback, secret, subscription string) error {
	key, ok := webhookKey(secret)
	if !ok {
		return errors.New("challenge_failed")
	}
	fingerprint := sha256.Sum256(key)
	cacheKey := credential + "\x00" + callback + "\x00" + hex.EncodeToString(fingerprint[:])
	if d.callbackRecentlyVerified(cacheKey) {
		return nil
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return errors.New("challenge_failed")
	}
	challenge := base64.RawURLEncoding.EncodeToString(raw)
	body, _ := json.Marshal(map[string]string{"type": "verification", "challenge": challenge})
	var response []byte
	status, err := d.send(ctx, callback, []string{secret}, subscription, "msg_verification_"+challenge[:16], body, &response)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Client.Timeout") {
			return errors.New("timeout")
		}
		return errors.New("unreachable")
	}
	var answer struct {
		Challenge string `json:"challenge"`
	}
	if status/100 != 2 || json.Unmarshal(response, &answer) != nil || subtle.ConstantTimeCompare([]byte(answer.Challenge), []byte(challenge)) != 1 {
		return errors.New("challenge_failed")
	}
	d.recordCallbackVerification(cacheKey)
	return nil
}

func (d *eventDispatcher) callbackRecentlyVerified(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.verified[key]
	if !ok || !d.now().Before(at.Add(eventVerificationTTL)) {
		delete(d.verified, key)
		return false
	}
	return true
}

func (d *eventDispatcher) recordCallbackVerification(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	var oldestKey string
	var oldest time.Time
	for candidate, at := range d.verified {
		if !now.Before(at.Add(eventVerificationTTL)) {
			delete(d.verified, candidate)
		} else if oldest.IsZero() || at.Before(oldest) {
			oldestKey, oldest = candidate, at
		}
	}
	if _, ok := d.verified[key]; !ok && len(d.verified) >= eventVerificationLimit {
		delete(d.verified, oldestKey)
	}
	d.verified[key] = now
}

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, prefix := range []string{"100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "0.0.0.0/8", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "2001:db8::/32", "fec0::/10"} {
		if netip.MustParsePrefix(prefix).Contains(ip) {
			return false
		}
	}
	return true
}

// newCallbackClient dials only public addresses it resolved itself, keeps the
// hostname for TLS and never follows redirects.
func newCallbackClient() *http.Client {
	dialer := &net.Dialer{}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			// Keep a single absolute socket deadline for the validated
			// address set; the transport retains the TLS hostname.
			dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return dialValidatedCallbackAddresses(dialCtx, network, port, addresses, allowPrivateEventCallbacks, dialer.DialContext)
		},
		TLSClientConfig:       &tls.Config{RootCAs: eventCallbackRoots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: eventDeliveryTimeout,
		MaxIdleConns:          8,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{Transport: transport, Timeout: eventDeliveryTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// Each attempt uses a numeric address from the same resolution, with the
// same address checks and no new DNS lookup or redirect.
func dialValidatedCallbackAddresses(ctx context.Context, network, port string, addresses []netip.Addr, allowPrivate bool, dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	lastErr := errors.New("callback host has no public address")
	eligible := func(ip netip.Addr) bool { return allowPrivate || publicAddress(ip) }
	remaining := 0
	for _, ip := range addresses {
		if eligible(ip) {
			remaining++
		}
	}
	deadline, bounded := ctx.Deadline()
	for _, ip := range addresses {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !eligible(ip) {
			continue
		}
		// Reserve time for later eligible addresses without extending the
		// total socket budget. A fast failure returns its unused share.
		attemptCtx, cancel := ctx, func() {}
		if bounded && remaining > 1 {
			attemptCtx, cancel = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(remaining))
		}
		remaining--
		conn, err := dial(attemptCtx, network, net.JoinHostPort(ip.Unmap().String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, lastErr
}

// capabilityWriter buffers an initialize or server/discover response and adds
// `events: {}` to the advertised server capabilities, in a JSON or SSE body.
type capabilityWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *capabilityWriter) Header() http.Header { return c.header }
func (c *capabilityWriter) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}
func (c *capabilityWriter) Write(data []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(data)
}
func (c *capabilityWriter) Flush() {}

func addEventsCapability(message []byte) []byte {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(message, &envelope) != nil || envelope["result"] == nil {
		return message
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(envelope["result"], &result) != nil || result["capabilities"] == nil {
		return message
	}
	var capabilities map[string]json.RawMessage
	if json.Unmarshal(result["capabilities"], &capabilities) != nil {
		return message
	}
	capabilities["events"] = json.RawMessage(`{}`)
	var err error
	if result["capabilities"], err = json.Marshal(capabilities); err != nil {
		return message
	}
	if envelope["result"], err = json.Marshal(result); err != nil {
		return message
	}
	updated, err := json.Marshal(envelope)
	if err != nil {
		return message
	}
	return updated
}

func (c *capabilityWriter) finish(w http.ResponseWriter) {
	body := c.body.Bytes()
	if strings.HasPrefix(c.header.Get("Content-Type"), "text/event-stream") {
		lines := bytes.Split(body, []byte("\n"))
		for i, line := range lines {
			if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
				lines[i] = append([]byte("data: "), addEventsCapability(data)...)
			}
		}
		body = bytes.Join(lines, []byte("\n"))
	} else {
		body = addEventsCapability(bytes.TrimSpace(body))
	}
	for name, values := range c.header {
		w.Header()[name] = values
	}
	w.Header().Del("Content-Length")
	status := c.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
