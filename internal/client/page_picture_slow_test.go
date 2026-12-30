package client_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
)

// A slow page, or a picture that waits its turn, takes longer than the ordinary
// 5 s header wait; the read must last for its whole budget.
func TestPagePictureOutlastsOrdinaryHeaderTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		select {
		case <-time.After(5500 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		write(w, 200, pagepicturemodel.Picture{Path: "/projects/project-one/jobs", Size: "desktop", State: "ready", FailedRequests: []string{}, Image: "aW1hZ2U="})
	}))
	defer server.Close()
	c := newClient(t, server)
	got, err := c.PagePicture(t.Context(), pagepicturemodel.Request{Page: "jobs", Size: "desktop"})
	if err != nil || got.State != "ready" {
		t.Fatal(got, err)
	}
}
