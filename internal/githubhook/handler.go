// Package githubhook authenticates GitHub delivery hints. Payloads never supply
// retained provider facts: the callback only queues fresh, scoped acquisition.
package githubhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// MaxBodyBytes is GitHub's own payload limit: a push of many commits is several
// MiB (4.5 MB on FireMUD, 22 Dec 2026), and GitHub never resends a refusal.
const MaxBodyBytes = 25 << 20

// The signature covers the whole body, so it must be held to be checked.
// Bodies above largeBodyBytes, or of unknown size, are read one at a time.
const largeBodyBytes = 1 << 20
const largeBodyWait = 5 * time.Second

// A sender is only verified once its body is in, so one that stalls gives up
// the large slot before the next large delivery stops waiting for it.
const largeBodyRead = 4 * time.Second
const deliveryLimit = 4096
const deliveryTTL = 10 * time.Minute

// Hint contains selectors only. BranchRef is a bare branch name from a push;
// HeadSHA is empty for a deleted branch. Metadata and CI select refresh lanes,
// never observed outcomes. Missing PR numbers are not a complete
// repository/PR inventory. The receiver owns scope, coalescing and fresh reads.
type Hint struct {
	RepositoryID int64
	Metadata     bool
	CI           bool
	PullNumbers  []int64
	HeadSHA      string
	BaseRef      string
	BranchRef    string
	// Started marks a check run that was created but has not finished. It
	// cannot move a verdict that is already pending, so receivers may skip
	// PRs whose current CI verdict is pending.
	Started bool
	// CheckName is the check run name or status context the event reports.
	// A receiver that knows the required checks of the PR's current verdict
	// may skip a named check outside them: it cannot move that verdict.
	CheckName string
	// Progress marks a workflow run or check suite that was requested or is
	// in progress. Any required check it produces reports itself, so it
	// cannot move a verdict already known for the same comparison.
	Progress bool
	// CompletedRunID is the workflow run a completed event reports, or zero.
	// It only wakes readers waiting for that run; they read the run afresh.
	CompletedRunID int64
}
type Callback func(context.Context, Hint) error

type receivedPushKey struct{}

// ReceivedPushAt returns the server's first receipt time for an authenticated
// branch-push delivery. It is a local clock observation.
func ReceivedPushAt(ctx context.Context) time.Time {
	at, _ := ctx.Value(receivedPushKey{}).(time.Time)
	return at
}

type delivery struct {
	event   string
	digest  [sha256.Size]byte
	done    bool
	expires time.Time
}
type Handler struct {
	secret     []byte
	callback   Callback
	mu         sync.Mutex
	deliveries map[string]*delivery
	now        func() time.Time
	telemetry  hookTelemetry
	large      chan struct{}
	largeWait  time.Duration
	largeRead  time.Duration
	refused    atomic.Uint64
}

// New copies an explicit private secret (32..4096 bytes). Its callback must
// promptly queue the hint or return an error; it must not acquire provider facts.
func New(secret []byte, callback Callback) (*Handler, error) {
	if len(secret) < 32 || len(secret) > 4096 || callback == nil {
		return nil, errors.New("githubhook requires a 32..4096-byte secret and a callback")
	}
	return &Handler{secret: append([]byte(nil), secret...), callback: callback, deliveries: map[string]*delivery{}, now: time.Now, large: make(chan struct{}, 1), largeWait: largeBodyWait, largeRead: largeBodyRead}, nil
}

// Refused counts deliveries since start that carried a signature and were
// turned away for good: too large, unverifiable or unreadable as a delivery.
// Temporary refusals and unsigned requests, which GitHub never sends, do not
// count.
func (h *Handler) Refused() uint64 { return h.refused.Load() }

var deliveryID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	eventLabel, outcome, signed := "unverified", "rejected_request", false
	defer func() {
		h.observeOutcome(r.Context(), eventLabel, outcome)
		if signed && (outcome == "rejected_request" || outcome == "rejected_signature" || outcome == "too_large") {
			h.refused.Add(1)
		}
	}()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Use POST.", http.StatusMethodNotAllowed)
		return
	}
	signatures := r.Header.Values("X-Hub-Signature-256")
	var signature []byte
	if len(signatures) == 1 {
		signature = decodeSignature(signatures[0])
	}
	if signature == nil {
		outcome = "rejected_signature"
		http.Error(w, "Invalid delivery signature.", http.StatusUnauthorized)
		return
	}
	signed = true
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || r.Header.Get("Content-Encoding") != "" {
		http.Error(w, "Use uncompressed JSON.", http.StatusUnsupportedMediaType)
		return
	}
	if r.ContentLength > MaxBodyBytes {
		outcome = "too_large"
		http.Error(w, "The delivery body is too large.", http.StatusRequestEntityTooLarge)
		return
	}
	large := r.ContentLength < 0 || r.ContentLength > largeBodyBytes
	if large {
		wait := time.NewTimer(h.largeWait)
		defer wait.Stop()
		select {
		case h.large <- struct{}{}:
			defer func() { <-h.large }()
		case <-wait.C:
			outcome = "capacity"
			http.Error(w, "Another large delivery is still being read.", http.StatusServiceUnavailable)
			return
		case <-r.Context().Done():
			outcome = "interrupted"
			http.Error(w, "The delivery was interrupted.", http.StatusServiceUnavailable)
			return
		}
		// A test recorder has no connection to set a deadline on.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.largeRead))
	}
	var buffer bytes.Buffer
	if large && r.ContentLength > 0 {
		// Only the one large delivery reserves its declared size up front.
		// ReadFrom needs spare room to see the end without growing again.
		buffer.Grow(int(r.ContentLength) + bytes.MinRead)
	}
	if _, err = buffer.ReadFrom(io.LimitReader(r.Body, MaxBodyBytes+1)); err != nil {
		outcome = "interrupted"
		http.Error(w, "The delivery body is unavailable.", http.StatusBadRequest)
		return
	}
	body := buffer.Bytes()
	if len(body) > MaxBodyBytes {
		outcome = "too_large"
		http.Error(w, "The delivery body is too large.", http.StatusRequestEntityTooLarge)
		return
	}
	// Only a body read to its end is done with the connection's deadline. The
	// server drains a refused one before it answers, and must not wait forever.
	if large {
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	}
	mac := hmac.New(sha256.New, h.secret)
	_, _ = mac.Write(body)
	if !hmac.Equal(mac.Sum(nil), signature) {
		outcome = "rejected_signature"
		http.Error(w, "Invalid delivery signature.", http.StatusUnauthorized)
		return
	}
	ids, events := r.Header.Values("X-GitHub-Delivery"), r.Header.Values("X-GitHub-Event")
	if len(ids) != 1 || !deliveryID.MatchString(ids[0]) || len(events) != 1 || len(events[0]) < 1 || len(events[0]) > 64 {
		http.Error(w, "Invalid delivery headers.", http.StatusBadRequest)
		return
	}
	event := events[0]
	eventLabel = "other"
	if knownEvent(event) {
		eventLabel = event
	}
	if !knownEvent(event) {
		outcome = "ignored"
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if strictjson.Validate(body) != nil {
		http.Error(w, "Invalid delivery JSON.", http.StatusBadRequest)
		return
	}
	hint, ignore, err := normalize(event, body)
	if err != nil {
		http.Error(w, "Invalid delivery selectors.", http.StatusBadRequest)
		return
	}
	if ignore {
		outcome = "ignored"
		w.WriteHeader(http.StatusNoContent)
		return
	}
	id := strings.ToLower(ids[0])
	digest := sha256.Sum256(body)
	h.mu.Lock()
	now := h.now()
	for key, entry := range h.deliveries {
		if entry.done && !now.Before(entry.expires) {
			delete(h.deliveries, key)
		}
	}
	if prior := h.deliveries[id]; prior != nil {
		conflict, done := prior.event != event || prior.digest != digest, prior.done
		h.mu.Unlock()
		if conflict {
			outcome = "conflict"
			http.Error(w, "Conflicting delivery identity.", http.StatusBadRequest)
			return
		}
		if !done {
			outcome = "inflight"
			http.Error(w, "The delivery is still being accepted.", http.StatusServiceUnavailable)
			return
		}
		outcome = "duplicate"
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if len(h.deliveries) >= deliveryLimit {
		h.mu.Unlock()
		outcome = "capacity"
		http.Error(w, "Delivery capacity is temporarily occupied.", http.StatusServiceUnavailable)
		return
	}
	entry := &delivery{event: event, digest: digest}
	h.deliveries[id] = entry
	h.mu.Unlock()
	ctx := r.Context()
	if event == "push" && hint.HeadSHA != "" {
		ctx = context.WithValue(ctx, receivedPushKey{}, now.UTC())
	}
	err = h.callback(ctx, hint)
	h.mu.Lock()
	if err != nil {
		delete(h.deliveries, id)
	} else {
		entry.done = true
		entry.expires = h.now().Add(deliveryTTL)
	}
	h.mu.Unlock()
	if err != nil {
		outcome = "callback_failed"
		http.Error(w, "The delivery could not be queued; retry this delivery.", http.StatusServiceUnavailable)
		return
	}
	outcome = "admitted"
	w.WriteHeader(http.StatusAccepted)
}

// decodeSignature returns the header's digest, or nil when it is malformed.
func decodeSignature(signature string) []byte {
	if len(signature) != len("sha256=")+sha256.Size*2 || !strings.HasPrefix(signature, "sha256=") {
		return nil
	}
	supplied, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil {
		return nil
	}
	return supplied
}
