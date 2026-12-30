// Package core owns durable identity, access, mutation receipts and events.
package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

type Scope struct {
	connector        bool
	activeAutomation bool
	PrincipalID      string
	ProjectID        string
	WorkerID         string
	tokenHash        string
	instanceID       string
	admin            bool
	instanceAdmin    bool
	siteSettings     bool
	readOnly         bool
	expiresAt        time.Time
	sessionProject   string
	sessionFamily    string
	sessionManage    bool
	// picture marks a page picture session, which may belong to a connector.
	picture       bool
	clientSession string
	workerContact *workerContactRegistration
	// allowArchived lets lifecycle actions and browser role checks
	// authorize an archived project. Ordinary writes leave it false.
	allowArchived bool
	// visitor marks a signed-out read of a published project. See WithVisitor.
	visitor bool
}

type Mutation struct {
	Operation, Target, Key string
	Request                any
	// LegacyReplayRequest optionally recognizes receipts written before an
	// operation added request fields. Only Request fingerprints new receipts.
	LegacyReplayRequest any
	// Budget extends the transaction deadline for a rare, deliberate bulk
	// write such as deleting a project. Zero keeps the normal deadline; it is
	// capped at one minute because it holds the single writer.
	Budget time.Duration
}

type Error struct {
	Code            string `json:"code"`
	Message         string `json:"message"`
	Status          int    `json:"-"`
	Details         any    `json:"details,omitempty"`
	bearerChallenge bool
}

func (e *Error) Error() string { return e.Message }
func Fail(code, message string, status int) error {
	return &Error{Code: code, Message: message, Status: status}
}

func NewID(prefix string) string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		panic("secure randomness unavailable")
	}
	return prefix + "_" + hex.EncodeToString(value[:])
}

// MaxResponseBytes is the service-owned ceiling for one encoded JSON response.
// List endpoints keep their own smaller item and byte budgets; this ceiling
// turns a runaway response into an explicit error instead of a body that
// clients must guess a limit for. Browser clients use the same value as their
// only response guard.
const MaxResponseBytes = 16 << 20

func WriteJSON(w http.ResponseWriter, status int, value any) {
	writeJSON(w, nil, status, value)
}

// WriteViewJSON lets a signed-in tab revalidate a recurring read. The caller
// has already checked access and assembled the current answer. Hash exactly
// those bytes, including any time-sensitive facts, before compression.
func WriteViewJSON(w http.ResponseWriter, r *http.Request, value any) {
	writeJSON(w, r, http.StatusOK, value)
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		WriteError(w, Fail("internal_error", "The response could not be encoded.", 500))
		return
	}
	if len(data)+1 > MaxResponseBytes {
		WriteError(w, Fail("response_too_large", "The response exceeds the service response ceiling; request a smaller page.", 500))
		return
	}
	if r != nil && r.Method == http.MethodGet && r.Header.Get("X-FC-Browser-Session") != "" && len(data) >= 512 && len(data) < 128<<10 {
		sum := sha256.Sum256(data)
		tag := `W/"fc-view-` + hex.EncodeToString(sum[:]) + `"`
		w.Header().Set("ETag", tag)
		if values := r.Header.Values("If-None-Match"); len(values) == 1 && values[0] == tag {
			w.Header().Set("Cache-Control", "no-store")
			if w.Header().Get("X-Request-ID") == "" {
				w.Header().Set("X-Request-ID", NewID("request"))
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	writeJSONBytes(w, status, data)
}

// writeJSONBytes writes a pre-encoded response that its caller has bounded.
func writeJSONBytes(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if w.Header().Get("X-Request-ID") == "" {
		w.Header().Set("X-Request-ID", NewID("request"))
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

func WriteError(w http.ResponseWriter, err error) {
	var failure *Error
	if !errors.As(err, &failure) {
		failure = &Error{Code: "internal_error", Message: "The operation could not be completed.", Status: 500}
	}
	if w.Header().Get("X-Request-ID") == "" {
		w.Header().Set("X-Request-ID", NewID("request"))
	}
	if failure.bearerChallenge && w.Header().Get("WWW-Authenticate") == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="FireController"`)
	}
	type envelope struct {
		Error     *Error `json:"error"`
		RequestID string `json:"request_id"`
	}
	requestID := w.Header().Get("X-Request-ID")
	data, encodeErr := json.Marshal(envelope{failure, requestID})
	status := failure.Status
	if encodeErr != nil || len(data) >= MaxResponseBytes {
		status = http.StatusInternalServerError
		fallback := &Error{Code: "internal_error", Message: "The operation could not be completed.", Status: status}
		data, _ = json.Marshal(envelope{fallback, requestID})
		if len(data) >= MaxResponseBytes {
			requestID = NewID("request")
			w.Header().Set("X-Request-ID", requestID)
			data, _ = json.Marshal(envelope{fallback, requestID})
		}
	}
	if failure.Code == "overloaded" && status == http.StatusServiceUnavailable {
		observeOverloadedResponse(w, err)
	}
	logMutationOverload(err, requestID)
	writeJSONBytes(w, status, data)
}
