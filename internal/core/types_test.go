package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteErrorRetainsRequestIDOnEncodingFailure(t *testing.T) {
	w := httptest.NewRecorder()
	w.Header().Set("X-Request-ID", "request_existing")
	WriteError(w, &Error{Code: "test_error", Status: http.StatusBadRequest, Details: make(chan struct{})})
	var response struct {
		Error     Error  `json:"error"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil ||
		w.Code != http.StatusInternalServerError || response.Error.Code != "internal_error" ||
		response.RequestID != "request_existing" || w.Header().Get("X-Request-ID") != response.RequestID {
		t.Fatalf("generic error lost its original request correlation: status=%d response=%+v err=%v", w.Code, response, err)
	}
}

func TestWriteErrorPreservesBoundedStructuredDetails(t *testing.T) {
	type detail struct {
		CurrentRevision int `json:"current_revision"`
	}
	w := httptest.NewRecorder()
	w.Header().Set("X-Request-ID", "request_details")
	want := detail{CurrentRevision: 4}
	failure := &Error{
		Code: "revision_conflict", Message: "Refresh the current revision.",
		Status: http.StatusConflict, Details: want,
	}
	WriteError(w, failure)
	var response struct {
		Error struct {
			Code    string  `json:"code"`
			Message string  `json:"message"`
			Details *detail `json:"details"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != failure.Status ||
		response.Error.Code != failure.Code || response.Error.Message != failure.Message ||
		response.Error.Details == nil || *response.Error.Details != want ||
		response.RequestID != "request_details" || w.Result().Header.Get("X-Request-ID") != response.RequestID {
		t.Fatalf("bounded structured error did not survive encoding: status=%d body=%s err=%v", w.Code, w.Body.String(), err)
	}
}
