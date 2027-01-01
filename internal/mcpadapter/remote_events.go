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
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// Remote MCP events follow ChatGPT's MCP Events contract (draft
// experimental-ext-triggers-events): the server advertises `events`, lists one
// event, and delivers it as a Standard Webhooks signed POST to the callback
// URL given in events/subscribe. See docs/remote-mcp.md#events.

const (
	attentionEvent         = "worker.attention"
	eventDefaultTTL        = 7 * 24 * time.Hour
	eventMaxTTL            = 30 * 24 * time.Hour
	eventMinTTL            = time.Hour
	eventPausedRecheck     = time.Minute
	eventIdleRecheck       = 10 * time.Minute
	eventUnwatchedRecheck  = 20 * time.Second
	eventVerificationTTL   = 24 * time.Hour
	eventVerificationLimit = 1024
	eventStorageRetry      = 30 * time.Second
	eventDeliveryTimeout   = 10 * time.Second
	eventPageLimit         = 100
	eventIDsInPayload      = 10
)

// Burst timing matches the local wake helper; tests shorten it.
var (
	eventSettle      = 20 * time.Second
	eventSettleCap   = 60 * time.Second
	eventMinInterval = 2 * time.Minute
	eventNow         = time.Now
)

var eventRetryDelays = [core.ConnectorEventMaxAttempts - 1]time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}

// Tests deliver to a loopback TLS receiver.
var (
	allowPrivateEventCallbacks = false
	eventCallbackRoots         *x509.CertPool
)

var attentionEventDefinition = map[string]any{
	"name":        attentionEvent,
	"description": "New FireController inbox messages (including Controller notices), or assigned jobs becoming ready to start, for one of this connector's workers. A burst arrives as one event. Read ordinary messages with inbox_list and jobs with jobs_assigned. Use inbox_list with attention=true for Controller subjects when recorded. For a Controller notice body, pass the conversation ID returned by inbox_list with attention=true to inbox_thread, including for notices without a subject. Remote MCP snapshot and replay do not include the unabridged native notice view. Pass the event's project only if the tool requires project, and pass worker_id as as_worker if the tool accepts it.",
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
func (d *eventDispatcher) serveEvents(w http.ResponseWriter, ctx context.Context, method string, body []byte, token, expected, protocolVersion string) {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.ID) == 0 || bytes.Equal(envelope.ID, []byte("null")) {
		core.WriteError(w, core.Fail("validation_failed", "Events methods are requests with an id.", http.StatusBadRequest))
		return
	}
	var result map[string]any
	var failure *rpcError
	switch method {
	case "events/list":
		result = map[string]any{"events": []any{attentionEventDefinition}}
	case "events/subscribe":
		result, failure = d.subscribe(ctx, envelope.Params, token, expected)
	case "events/unsubscribe":
		result, failure = d.unsubscribe(ctx, envelope.Params, token, expected)
	}
	if failure == nil && result != nil && protocolVersion == "2026-07-28" {
		result["resultType"] = "complete"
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
	args, ok := decodeAttentionArguments(params.Arguments)
	if !ok {
		return params, args, invalidEventParams("Arguments take project and optional worker_id.")
	}
	if params.Delivery.Mode != "webhook" || !validCallbackURL(params.Delivery.URL) {
		return params, args, invalidEventParams("Delivery needs mode webhook and an HTTPS callback URL without credentials or fragment.")
	}
	return params, args, nil
}

func decodeAttentionArguments(raw json.RawMessage) (attentionArguments, bool) {
	var args attentionArguments
	var fields map[string]*string
	if strictjson.Validate(raw) != nil || json.Unmarshal(raw, &fields) != nil {
		return args, false
	}
	for name, value := range fields {
		if value == nil || *value == "" || len(*value) > 128 {
			return attentionArguments{}, false
		}
		switch name {
		case "project":
			args.Project = *value
		case "worker_id":
			args.WorkerID = *value
		default:
			return attentionArguments{}, false
		}
	}
	return args, args.Project != ""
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

func eventTTL(ms int64) time.Duration {
	return time.Duration(min(max(ms, eventMinTTL.Milliseconds()), eventMaxTTL.Milliseconds())) * time.Millisecond
}

func (d *eventDispatcher) subscribe(ctx context.Context, raw json.RawMessage, token, expected string) (map[string]any, *rpcError) {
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
			ttl = eventTTL(ms)
		} else {
			return nil, invalidEventParams("ttlMs is a positive number of milliseconds or null.")
		}
	}
	target, err := d.store.ConnectorEventTarget(ctx, token, expected, args.Project, args.WorkerID)
	if err != nil {
		return nil, eventTargetFailure(err)
	}
	id := subscriptionID(target, params.Delivery.URL)
	if err := d.store.CheckConnectorEventSubscriptionCapacity(ctx, target.CredentialID, id); err != nil {
		return nil, eventTargetFailure(err)
	}
	witness, err := d.store.InspectConnectorEventSave(ctx, target, id)
	if err != nil {
		return nil, eventTargetFailure(err)
	}
	if err := d.verify(ctx, target.CredentialID, params.Delivery.URL, params.Delivery.Secret, id); err != nil {
		return nil, &rpcError{code: -32015, message: "The callback endpoint failed verification.", data: map[string]string{"reason": err.Error()}}
	}
	expires := d.now().Add(ttl).UTC()
	if err := d.admitLifecycle(ctx); err != nil {
		return nil, eventTargetFailure(err)
	}
	defer func() { <-d.lifecycle }()
	saved, err := d.store.SaveVerifiedConnectorEventSubscription(ctx, core.ConnectorEventSubscription{
		ID: id, CredentialID: target.CredentialID, PrincipalID: target.PrincipalID, ProjectID: target.ProjectID, WorkerID: target.WorkerID,
		Name: attentionEvent, Arguments: string(params.Arguments), CallbackURL: params.Delivery.URL, Secret: params.Delivery.Secret, ExpiresAt: expires,
	}, target, witness)
	if err != nil {
		return nil, eventTargetFailure(err)
	}
	d.ensure(saved.Key())
	return map[string]any{"id": saved.ID, "refreshBefore": expires.Format(time.RFC3339), "cursor": nil, "truncated": false}, nil
}

func (d *eventDispatcher) unsubscribe(ctx context.Context, raw json.RawMessage, token, expected string) (map[string]any, *rpcError) {
	params, args, failure := decodeSubscribeParams(raw)
	if failure != nil {
		return nil, failure
	}
	if err := d.admitLifecycle(ctx); err != nil {
		return nil, eventTargetFailure(err)
	}
	defer func() { <-d.lifecycle }()
	removed, err := d.store.UnsubscribeConnectorEvent(ctx, token, expected, args.Project, args.WorkerID, params.Name, params.Delivery.URL)
	if err != nil {
		return nil, eventTargetFailure(err)
	}
	if removed.ID != "" {
		d.stop(removed)
	}
	return map[string]any{}, nil
}

type eventLoop struct {
	cancel  context.CancelFunc
	restart bool
}

// eventDispatcher owns one delivery loop per stored subscription.
type eventDispatcher struct {
	store                          *core.Store
	lifetime                       context.Context
	client                         *http.Client
	now                            func() time.Time
	settle, settleCap, minInterval time.Duration

	lifecycle chan struct{} // orders store writes with their loop changes
	cancel    context.CancelFunc
	workers   sync.WaitGroup
	mu        sync.Mutex
	running   map[core.ConnectorEventKey]*eventLoop
	verified  map[string]time.Time
}

func newEventDispatcher(lifetime context.Context, store *core.Store) *eventDispatcher {
	ctx, cancel := context.WithCancel(lifetime)
	return &eventDispatcher{store: store, lifetime: ctx, cancel: cancel, lifecycle: make(chan struct{}, 1), client: newCallbackClient(), now: eventNow,
		settle: eventSettle, settleCap: eventSettleCap, minInterval: eventMinInterval,
		running: map[core.ConnectorEventKey]*eventLoop{}, verified: map[string]time.Time{}}
}

// admitLifecycle lets canceled callers leave the shared request pool even
// while another mutation owns the ordered commit-and-loop update.
func (d *eventDispatcher) admitLifecycle(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.lifetime.Done():
		return d.lifetime.Err()
	case d.lifecycle <- struct{}{}:
	}
	err := ctx.Err()
	if err == nil {
		err = d.lifetime.Err()
	}
	if err != nil {
		<-d.lifecycle
	}
	return err
}

// start resumes delivery for every stored subscription.
func (d *eventDispatcher) start() {
	d.workers.Go(func() {
		resumeEventSubscriptions(d.lifetime, eventStorageRetry, d.store.ConnectorEventSubscriptions, d.ensure)
	})
}

func (d *eventDispatcher) close() {
	d.mu.Lock()
	d.cancel()
	d.mu.Unlock()
	d.workers.Wait()
}

func resumeEventSubscriptions(ctx context.Context, delay time.Duration, list func(context.Context) ([]core.ConnectorEventSubscription, error), ensure func(core.ConnectorEventKey)) {
	for ctx.Err() == nil {
		subs, err := list(ctx)
		if err == nil {
			for _, sub := range subs {
				ensure(sub.Key())
			}
			return
		}
		if ctx.Err() == nil {
			slog.Warn("mcp_events_load_failed", "error", err)
		}
		if !sleepCtx(ctx, delay) {
			return
		}
	}
}

func (d *eventDispatcher) ensure(key core.ConnectorEventKey) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lifetime.Err() != nil {
		return
	}
	if loop := d.running[key]; loop != nil {
		// Reuse the existing loop. If it is already on its way out,
		// the newly stored subscription must still get a dispatcher.
		loop.restart = true
		return
	}
	d.startLoopLocked(key)
}

func (d *eventDispatcher) startLoopLocked(key core.ConnectorEventKey) {
	ctx, cancel := context.WithCancel(d.lifetime)
	loop := &eventLoop{cancel: cancel}
	d.running[key] = loop
	d.workers.Go(func() {
		defer func() {
			cancel()
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.running, key)
			if loop.restart && d.lifetime.Err() == nil {
				d.startLoopLocked(key)
			}
		}()
		d.run(ctx, key)
	})
}

func (d *eventDispatcher) stop(key core.ConnectorEventKey) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if loop := d.running[key]; loop != nil {
		loop.restart = false
		loop.cancel()
	}
}

func eventExpired(sub core.ConnectorEventSubscription, now time.Time) bool {
	return !sub.ExpiresAt.IsZero() && !now.Before(sub.ExpiresAt)
}

func (d *eventDispatcher) expire(ctx context.Context, key core.ConnectorEventKey) (bool, error) {
	return d.store.DropConnectorEventSubscription(ctx, key, core.ConnectorEventExpired, d.now())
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

// commitEventPosition retries only storage, never callback delivery. The
// writer bounds each attempt, and the retry sleep respects loop cancellation.
func commitEventPosition(ctx context.Context, delay time.Duration, key core.ConnectorEventKey, head int64, advance func(context.Context, core.ConnectorEventKey, int64) (bool, error)) bool {
	for ctx.Err() == nil {
		current, err := advance(ctx, key, head)
		if err == nil {
			return current
		}
		if !sleepCtx(ctx, delay) {
			break
		}
	}
	return false
}

func pendingEventPage(items []core.ConnectorAttention, worker string) (pending []core.ConnectorAttention, more bool) {
	pending = items[:0:0]
	for _, item := range items {
		if item.Kind != "message" || item.Sender != worker {
			pending = append(pending, item)
		}
	}
	return pending, len(items) >= eventPageLimit
}

func eventIdleDelay(hints <-chan struct{}) time.Duration {
	if hints == nil {
		return eventUnwatchedRecheck
	}
	return eventIdleRecheck
}

// A subscription keeps at most one hint slot. A failed acquisition leaves
// the loop on its existing fallback poll; reads still determine eligibility.
type eventWorkerWatch struct {
	hints   <-chan struct{}
	release func()
}

func (w *eventWorkerWatch) acquire(sub core.ConnectorEventSubscription, watch func(string, string, string) (<-chan struct{}, func(), error)) {
	if w.hints == nil {
		hints, release, err := watch(sub.PrincipalID, sub.ProjectID, sub.WorkerID)
		if err == nil {
			w.hints, w.release = hints, release
		}
	}
}

func (w *eventWorkerWatch) close() {
	if w.release != nil {
		w.release()
		w.hints, w.release = nil, nil
	}
}

type eventBurstClock struct {
	first, last time.Time
	latest      int64
}

func (c *eventBurstClock) observe(now time.Time, newest int64) {
	if c.first.IsZero() {
		c.first, c.last, c.latest = now, now, newest
	} else if newest > c.latest {
		c.last, c.latest = now, newest
	}
}

func (c eventBurstClock) due(settle, cap time.Duration) time.Time {
	return minEventTime(c.last.Add(settle), c.first.Add(cap))
}

func minEventTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// The sleep only schedules the next storage recheck. The retry deadline
// remains owned by the attempt reservation, not this local timer.
func pendingEventRetrySleep(now, expires, due time.Time) time.Duration {
	wait := min(due.Sub(now), eventPausedRecheck)
	if !expires.IsZero() {
		wait = min(wait, expires.Sub(now))
	}
	return max(0, wait)
}

// run waits for attention, coalesces a burst like the local wake helper
// (20 s of quiet, at most 60 s, deliveries at least 2 minutes apart) and
// delivers one event per burst.
func (d *eventDispatcher) run(ctx context.Context, key core.ConnectorEventKey) {
	sub, ok, err := d.store.ConnectorEventSubscription(ctx, key)
	for err != nil && sleepCtx(ctx, eventStorageRetry) {
		sub, ok, err = d.store.ConnectorEventSubscription(ctx, key)
	}
	if err != nil || !ok {
		return
	}
	var watch eventWorkerWatch
	watch.acquire(sub, d.store.WatchConnectorWorker)
	defer watch.close()
	retryWatch := false
	var burst eventBurstClock
	var lastDelivery time.Time
	for ctx.Err() == nil {
		sub, ok, err = d.store.ConnectorEventSubscription(ctx, key)
		if err != nil {
			if !sleepCtx(ctx, 30*time.Second) {
				return
			}
			continue
		}
		if !ok {
			return
		}
		if eventExpired(sub, d.now()) {
			gone, err := d.expire(ctx, key)
			if (err == nil && gone) || (err != nil && !sleepCtx(ctx, eventStorageRetry)) {
				return
			}
			continue
		}
		frozen, present, err := d.store.ConnectorEventPending(ctx, key)
		if err != nil {
			if !sleepCtx(ctx, eventStorageRetry) {
				return
			}
			continue
		}
		if !present {
			return
		}
		if frozen.ID != "" {
			if !d.deliverPending(ctx, sub, frozen) {
				return
			}
			deliveredAt := d.now()
			if !commitEventPosition(ctx, eventStorageRetry, key, frozen.Through, func(ctx context.Context, key core.ConnectorEventKey, _ int64) (bool, error) {
				return d.store.SettleConnectorEventPending(ctx, key, frozen)
			}) {
				return
			}
			burst, lastDelivery = eventBurstClock{}, deliveredAt
			continue
		}
		// Reacquire before the durable read: an event committed before
		// acquisition is in this read, and later commits can signal the watch.
		if retryWatch {
			watch.acquire(sub, d.store.WatchConnectorWorker)
			retryWatch = false
		}
		items, head, latest, paused, err := d.store.ConnectorWorkerAttentionWithLatest(ctx, sub, eventPageLimit)
		if errors.Is(err, core.ErrConnectorEventCreationGone) {
			return
		}
		if errors.Is(err, core.ErrConnectorEventAccess) {
			gone, dropErr := d.store.DropConnectorEventSubscription(ctx, key, core.ConnectorEventAccessLost, d.now())
			if gone {
				return
			}
			if dropErr != nil && !sleepCtx(ctx, eventStorageRetry) {
				return
			}
			continue
		}
		if err != nil {
			if !sleepCtx(ctx, 30*time.Second) {
				return
			}
			continue
		}
		pending, full := pendingEventPage(items, sub.WorkerID)
		if len(pending) == 0 {
			burst = eventBurstClock{}
			if head > sub.After {
				if !commitEventPosition(ctx, eventStorageRetry, key, head, func(ctx context.Context, key core.ConnectorEventKey, after int64) (bool, error) {
					live, err := d.store.AdvanceConnectorEventSubscription(ctx, key, after)
					if errors.Is(err, core.ErrConnectorEventAdvanceExpired) {
						return true, nil // Re-enter the normal expiry cleanup.
					}
					return live, err
				}) {
					return
				}
				// An inspected sequence window can be full of other workers'
				// events; keep draining until an empty window is reached.
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-watch.hints:
			case <-time.After(eventIdleDelay(watch.hints)):
				retryWatch = watch.hints == nil
			}
			continue
		}
		now := d.now()
		burst.observe(now, latest)
		due := burst.due(d.settle, d.settleCap)
		if next := lastDelivery.Add(d.minInterval); next.After(due) {
			due = next
		}
		if paused {
			due = now.Add(eventPausedRecheck)
		}
		if wait := due.Sub(now); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-watch.hints:
			case <-time.After(wait):
			}
			continue
		}
		// Commit the whole examined head, including trailing suppressed items,
		// separately from the last externally visible sequence in eventID.
		delivery := d.buildPendingEvent(ctx, sub, pending, head, full)
		if !commitEventPosition(ctx, eventStorageRetry, key, head, func(ctx context.Context, key core.ConnectorEventKey, _ int64) (bool, error) {
			return d.store.StageConnectorEventPending(ctx, key, delivery)
		}) {
			return
		}
		// Reload the committed envelope rather than building from a new page.

	}
}

func (d *eventDispatcher) attentionPayload(ctx context.Context, sub core.ConnectorEventSubscription, items []core.ConnectorAttention, full bool) map[string]any {
	project, err := d.store.ProjectHandle(ctx, sub.ProjectID)
	if err != nil || project == "" {
		project = sub.ProjectID
	}
	messageIDs, jobIDs := []string{}, []string{}
	messages := 0
	seenJobs := make(map[string]struct{})
	for _, item := range items {
		if item.Kind == "message" {
			messages++
			if len(messageIDs) < eventIDsInPayload {
				messageIDs = append(messageIDs, item.ID)
			}
		} else {
			if _, seen := seenJobs[item.ID]; seen {
				continue
			}
			seenJobs[item.ID] = struct{}{}
			if len(jobIDs) < eventIDsInPayload {
				jobIDs = append(jobIDs, item.ID)
			}
		}
	}
	jobs := len(seenJobs)
	messageLabel, jobLabel := "messages", "jobs"
	if messages == 1 {
		messageLabel = "message"
	}
	if jobs == 1 {
		jobLabel = "job"
	}
	summary := fmt.Sprintf("FireController: %d new %s and %d %s ready for worker %s in project %s.", messages, messageLabel, jobs, jobLabel, sub.WorkerID, project)
	if full {
		summary += " More activity may be pending."
	}
	summary += " " + attentionReadGuidance(project, sub.WorkerID)
	return map[string]any{"project": project, "project_id": sub.ProjectID, "worker_id": sub.WorkerID, "messages": messages, "jobs_ready": jobs,
		"message_ids": messageIDs, "job_ids": jobIDs, "summary": summary}
}

// The receiver's advertised tool schema determines its selector mode. A
// retained subscription does not pin that mode across connector changes.
func attentionReadGuidance(project, worker string) string {
	return fmt.Sprintf("Read ordinary messages with inbox_list and jobs with jobs_assigned. Use inbox_list with attention=true for Controller subjects when recorded. For a Controller notice body, pass the conversation ID returned by inbox_list with attention=true to inbox_thread, including for notices without a subject. Remote MCP snapshot and replay do not include the unabridged native notice view. If the tool requires project, use %s. If it accepts as_worker, use %s.", project, worker)
}

func (d *eventDispatcher) buildPendingEvent(ctx context.Context, sub core.ConnectorEventSubscription, items []core.ConnectorAttention, head int64, full bool) core.ConnectorEventPending {
	last := items[len(items)-1]
	eventID := "evt_" + strings.TrimPrefix(sub.ID, "sub_") + "_" + strconv.FormatInt(last.Sequence, 10)
	occurred, err := time.Parse(time.RFC3339Nano, last.CreatedAt)
	if err != nil {
		// Older retained metadata may not carry a usable occurrence time.
		occurred = d.now()
	}
	body, _ := json.Marshal(map[string]any{"eventId": eventID, "name": attentionEvent, "timestamp": occurred.UTC().Format(time.RFC3339Nano),
		"data": d.attentionPayload(ctx, sub, items, full), "cursor": nil})
	return core.ConnectorEventPending{ID: eventID, Body: string(body), Prior: sub.After, Through: head}
}

// deliverPending returns true once the envelope can be settled. A failed
// storage operation never sends a callback or changes the frozen envelope.
func (d *eventDispatcher) deliverPending(ctx context.Context, sub core.ConnectorEventSubscription, frozen core.ConnectorEventPending) bool {
	key := sub.Key()
	for ctx.Err() == nil {
		current, state, due, err := d.store.ReserveConnectorEventAttempt(ctx, sub, frozen, d.now, eventRetryDelays)
		if errors.Is(err, core.ErrConnectorEventAccess) {
			gone, dropErr := d.store.DropConnectorEventSubscription(ctx, key, core.ConnectorEventAccessLost, d.now())
			if gone {
				return false
			}
			if dropErr != nil && !sleepCtx(ctx, eventStorageRetry) {
				return false
			}
			continue
		}
		if err != nil {
			if !sleepCtx(ctx, eventStorageRetry) {
				return false
			}
			continue
		}
		switch state {
		case core.ConnectorEventAttemptGone:
			return false
		case core.ConnectorEventAttemptExpired:
			gone, err := d.expire(ctx, key)
			if (err == nil && gone) || (err != nil && !sleepCtx(ctx, eventStorageRetry)) {
				return false
			}
			continue
		case core.ConnectorEventAttemptPaused:
			if !sleepCtx(ctx, eventPausedRecheck) {
				return false
			}
			continue
		case core.ConnectorEventAttemptWait:
			if wait := pendingEventRetrySleep(d.now(), current.ExpiresAt, due); wait > 0 && !sleepCtx(ctx, wait) {
				return false
			}
			continue
		case core.ConnectorEventAttemptExhausted:
			slog.Warn("mcp_events_delivery_failed", "subscription", key.ID, "event", frozen.ID, "reason", "retry_budget_exhausted")
			return true
		case core.ConnectorEventAttemptReady:
			// Nothing outside the writer transaction can reserve another
			// attempt for this creation without seeing the new budget.
		default:
			return false
		}
		status, err := d.post(ctx, current, frozen.ID, []byte(frozen.Body))
		switch {
		case err == nil && status/100 == 2:
			slog.Info("mcp_events_delivered", "subscription", key.ID, "event", frozen.ID)
			return true
		case status == http.StatusGone:
			for ctx.Err() == nil {
				removed, err := d.store.DropConnectorEventDelivery(ctx, current)
				if err == nil {
					// 410 ends this burst. A matching revision was deleted;
					// otherwise settle only the original creation/envelope.
					return !removed
				}
				if !sleepCtx(ctx, eventStorageRetry) {
					return false
				}
			}
		case status == http.StatusRequestEntityTooLarge:
			slog.Warn("mcp_events_delivery_failed", "subscription", key.ID, "event", frozen.ID, "status", status)
			return true
		}
		if wait := pendingEventRetrySleep(d.now(), current.ExpiresAt, due); wait > 0 && !sleepCtx(ctx, wait) {
			return false
		}
	}
	return false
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
	if sub.ConnectorEventPreviousSigningKeyActive(d.now()) {
		secrets = append(secrets, sub.PreviousSecret)
	}
	return secrets
}

func (d *eventDispatcher) post(ctx context.Context, sub core.ConnectorEventSubscription, id string, body []byte) (int, error) {
	if !sub.ExpiresAt.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, sub.ExpiresAt)
		defer cancel()
	}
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
	allowPrivate, roots := allowPrivateEventCallbacks, eventCallbackRoots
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
			// Keep the original socket dial budget for the whole address
			// set. The HTTP transport retains the original TLS server name.
			dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			return dialValidatedCallbackAddresses(dialCtx, network, port, addresses, allowPrivate, dialer.DialContext)
		},
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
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
