package historycollect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (e *Engine) Register(mux apiroutes.Registrar) {
	base := "/api/v1/projects/{project_id}/history/collections"
	private := apiroutes.Private(mux)
	register := func(pattern string, handler http.HandlerFunc) {
		private.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if len(r.Header.Values("X-FC-Instance")) == 0 {
				core.WriteError(w, core.Fail("validation_failed", "Provide one expected instance identity.", http.StatusBadRequest))
				return
			}
			handler(w, r)
		})
	}
	register("POST "+base, e.enqueueHTTP)
	register("GET "+base+"/{collection_id}", e.readHTTP)
	register("POST "+base+"/{collection_id}/resume", e.changeHTTP("resume"))
	register("POST "+base+"/{collection_id}/cancel", e.changeHTTP("cancel"))
	register("GET "+base+"/{collection_id}/pages", e.pagesHTTP)
	register("GET "+base+"/{collection_id}/pages/{page_id}", e.captureHTTP)
}

func (e *Engine) pagesHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := e.retainedReadScope(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "limit", "cursor")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	limit := 5
	if value, present := query["limit"]; present {
		limit, err = strconv.Atoi(value[0])
		if err != nil || strconv.Itoa(limit) != value[0] {
			core.WriteError(w, invalidPageLimit())
			return
		}
	}
	value, err := e.Pages(r.Context(), scope, r.PathValue("collection_id"), limit, query.Get("cursor"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}

// Allow the capture read and bounded body transfer to share both of the
// client's ten-second phases. The caller's earlier context still applies.
const captureWriteBudget = 20 * time.Second

// Keep large capture transfers below the eight-reader pool's capacity.
const maxConcurrentCaptureResponses = 4

func (e *Engine) captureHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := e.retainedReadScope(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	// Hold capacity through encoding and writing, after the DB reader returns.
	select {
	case e.captureHTTPActive <- struct{}{}:
		defer func() { <-e.captureHTTPActive }()
	default:
		w.Header().Set("Retry-After", "1")
		core.WriteError(w, core.Fail("capture_busy", "History capture transfers are busy. Retry shortly.", http.StatusServiceUnavailable))
		return
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(captureWriteBudget)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		core.WriteError(w, core.Fail("internal_error", "The capture response deadline could not be established.", http.StatusInternalServerError))
		return
	}
	value, err := e.Capture(r.Context(), scope, r.PathValue("collection_id"), r.PathValue("page_id"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}

func responseDeadline(w http.ResponseWriter, seconds int, headroom time.Duration) error {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Duration(seconds)*time.Second + headroom))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return core.Fail("internal_error", "The response deadline could not be established; no action was accepted.", 500)
	}
	return nil
}

func (e *Engine) enqueueHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Prefer")
	scope, err := e.store.Scope(r, "write")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	seconds, err := core.WaitPreference(r, 2)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var selection Selection
	if err := core.ReadJSON(w, r, &selection); err != nil {
		core.WriteError(w, err)
		return
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	// Reserve both two-second writer phases before the wait, in addition
	// to the existing read/response headroom after observation ends.
	if err := responseDeadline(w, seconds, 9*time.Second); err != nil {
		core.WriteError(w, err)
		return
	}
	w.Header().Set("Preference-Applied", "wait="+strconv.Itoa(seconds))
	receipt, err := e.Enqueue(r.Context(), scope, key, selection)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var accepted Receipt
	if json.Unmarshal(receipt, &accepted) != nil {
		acceptedWaitError(w, "", storageError())
		return
	}
	if seconds > 0 {
		operation, expired, err := e.waitWithReadAdmission(r.Context(), scope, accepted.ID, time.Duration(seconds)*time.Second, core.RetryReadAdmission)
		if err != nil {
			if detached, detachErr := e.acceptedWaitDetached(r.Context(), scope, accepted.ID, err); detached {
				core.WriteJSON(w, http.StatusAccepted, receipt)
				return
			} else {
				err = detachErr
			}
		}
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "overloaded" {
			if details, ok := failure.Details.(map[string]string); ok && details["reason"] == "collection_wait_capacity" {
				// Admission did not start an observation. The read can
				// only verify current authority for the original receipt.
				_, err = e.Read(r.Context(), scope, accepted.ID)
				expired = true
			}
		}
		if err != nil {
			acceptedWaitError(w, accepted.ID, err)
			return
		}
		if !expired && (operation.State == "completed" || operation.State == "paused" || operation.State == "canceled") {
			core.WriteJSON(w, http.StatusOK, operation)
			return
		}
	}
	core.WriteJSON(w, http.StatusAccepted, receipt)
}

func acceptedWaitError(w http.ResponseWriter, id string, err error) {
	failure := core.Error{Code: "internal_error", Status: 500}
	var original *core.Error
	if errors.As(err, &original) {
		failure = *original
	}
	failure.Message = "The accepted collection result is unavailable; retry the same request and key."
	failure.Details = map[string]any{"outcome_unknown": true, "operation_id": id}
	core.WriteError(w, &failure)
}

// Bound scope admission independently of the requested observation window.
const collectionReadScopeBudget = 2 * time.Second

func (e *Engine) retainedReadScope(r *http.Request) (core.Scope, error) {
	admission, cancel := context.WithTimeout(r.Context(), collectionReadScopeBudget)
	defer cancel()
	return e.store.RetainedProjectReadScope(r.WithContext(admission), "write")
}

func (e *Engine) readHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Prefer")
	scope, err := e.retainedReadScope(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	seconds, err := core.WaitPreference(r, 0)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if err := responseDeadline(w, seconds, 5*time.Second); err != nil {
		core.WriteError(w, err)
		return
	}
	value, err := e.Wait(r.Context(), scope, r.PathValue("collection_id"), time.Duration(seconds)*time.Second)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	w.Header().Set("Preference-Applied", "wait="+strconv.Itoa(seconds))
	core.WriteJSON(w, http.StatusOK, value)
}

func (e *Engine) changeHTTP(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := e.store.Scope(r, "write")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
			core.WriteError(w, err)
			return
		}
		var request struct {
			ExpectedRevision *int64 `json:"expected_revision"`
		}
		if err := core.ReadJSON(w, r, &request); err != nil {
			core.WriteError(w, err)
			return
		}
		if request.ExpectedRevision == nil {
			core.WriteError(w, core.Fail("validation_failed", "Read the collection's current revision and send it as expected_revision.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		// Reserve both writer phases and response time after reading the body.
		if err := responseDeadline(w, 0, 5*time.Second); err != nil {
			core.WriteError(w, err)
			return
		}
		value, err := e.Change(r.Context(), scope, r.PathValue("collection_id"), key, action, *request.ExpectedRevision)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, value)
	}
}
