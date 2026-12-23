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
	apiroutes.Private(mux).HandleFunc("POST "+base, e.enqueueHTTP)
	apiroutes.Private(mux).HandleFunc("GET "+base+"/{collection_id}", e.readHTTP)
	apiroutes.Private(mux).HandleFunc("POST "+base+"/{collection_id}/resume", e.changeHTTP("resume"))
	apiroutes.Private(mux).HandleFunc("POST "+base+"/{collection_id}/cancel", e.changeHTTP("cancel"))
	apiroutes.Private(mux).HandleFunc("GET "+base+"/{collection_id}/pages", e.pagesHTTP)
	apiroutes.Private(mux).HandleFunc("GET "+base+"/{collection_id}/pages/{page_id}", e.captureHTTP)
}

// Keep GET authorization admission separate from the retained read or wait.
// Match the event-stream admission budget without shortening worker presence.
func (e *Engine) authorizeRead(r *http.Request) (core.Scope, error) {
	admission, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	return apiroutes.AuthorizeWithLifetime(e.store, r.WithContext(admission), r.Context())
}

func (e *Engine) pagesHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := e.authorizeRead(r)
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
			core.WriteError(w, invalid())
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

func (e *Engine) captureHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := e.authorizeRead(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	// The capture read and its bounded body transfer share the client's
	// 20-second budget, past the server's default write timeout.
	if err := responseDeadline(w, 15); err != nil {
		core.WriteError(w, err)
		return
	}
	value, err := e.Capture(r.Context(), scope, r.PathValue("collection_id"), r.PathValue("page_id"))
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}

func responseDeadline(w http.ResponseWriter, seconds int) error {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Duration(seconds+5) * time.Second))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return core.Fail("internal_error", "The response deadline could not be established; no action was accepted.", 500)
	}
	return nil
}

func (e *Engine) enqueueHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Prefer")
	scope, err := apiroutes.Authorize(e.store, r)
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
	if err := responseDeadline(w, seconds); err != nil {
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
				// Capacity fallback can recheck current authority, not qualify a terminal result.
				_, err = e.Read(r.Context(), scope, accepted.ID)
				expired = true
			}
		}
		if err != nil {
			acceptedWaitError(w, accepted.ID, err)
			return
		}
		if !expired && observableTerminalCollectionState(operation.State) {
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

func (e *Engine) readHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Prefer")
	scope, err := e.authorizeRead(r)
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
	if err := responseDeadline(w, seconds); err != nil {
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
		scope, err := apiroutes.Authorize(e.store, r)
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
			core.WriteError(w, invalid())
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		// Reserve response time after reading the body.
		if err := responseDeadline(w, 0); err != nil {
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
