package client_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestProjectMapEditorialClientExactBoundPage(t *testing.T) {
	var reads atomic.Int64
	entry := mapEntry()
	entry.Position = 42
	other := entry
	other.ID = "entry-two"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		n := reads.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/v1/projects/project-one/map/editorial" || r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("X-FC-Instance") != "instance-one" {
			t.Error("selected read changed scope/path", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		if n == 1 {
			if q.Get("limit") != "5" || q.Get("cursor") != "" || len(q) != 1 {
				t.Error("wrong default query", q)
			}
			write(w, 200, client.Page[client.ProjectMapEntry]{Items: []client.ProjectMapEntry{entry}, Cursor: "continue-one", HasMore: true})
		} else {
			if q.Get("limit") != "1" || q.Get("cursor") != "continue-one" || len(q) != 2 {
				t.Error("wrong continuation", q)
			}
			write(w, 200, client.Page[client.ProjectMapEntry]{Items: []client.ProjectMapEntry{other}})
		}
	}))
	defer server.Close()
	c := newClient(t, server)
	first, err := c.ProjectMapEditorial(t.Context(), client.PageOptions{})
	if err != nil || first.Cursor != "continue-one" || !first.HasMore || !reflect.DeepEqual(first.Items, []client.ProjectMapEntry{entry}) || reads.Load() != 1 {
		t.Fatal(first, err, reads.Load())
	}
	next, err := c.ProjectMapEditorial(t.Context(), client.PageOptions{Limit: 1, Cursor: first.Cursor})
	if err != nil || next.HasMore || !reflect.DeepEqual(next.Items, []client.ProjectMapEntry{other}) || reads.Load() != 2 {
		t.Fatal(next, err, reads.Load())
	}
	for _, opts := range []client.PageOptions{{Limit: -1}, {Limit: 11}, {Cursor: " padded"}, {Cursor: "x\n"}} {
		_, err := c.ProjectMapEditorial(t.Context(), opts)
		var failure *client.Error
		if !errors.As(err, &failure) || failure.Code != "validation_failed" || failure.Status != http.StatusBadRequest ||
			failure.Action != "Use a limit from 1 to 10 and only a valid editorial cursor." {
			t.Fatal("invalid options guidance", opts, failure, err)
		}
	}
	_, err = c.ProjectMapEntries(t.Context(), client.PageOptions{Limit: 101}, client.ProjectMapFilter{})
	var failure *client.Error
	if !errors.As(err, &failure) || failure.Code != "validation_failed" || failure.Status != http.StatusBadRequest ||
		failure.Action != "Use explicit resource IDs and a limit from 1 to 100." {
		t.Fatal("compact read guidance", failure, err)
	}
	if reads.Load() != 2 {
		t.Fatal("invalid request reached server")
	}
}

func TestProjectMapEditorialClientRejectsUntrustedPage(t *testing.T) {
	a := mapEntry()
	a.Position = 2
	b := a
	b.ID = "entry-two"
	foreign, archived, sameID, late := b, b, b, b
	foreign.ProjectID = "foreign-project"
	archived.Archived = true
	sameID.ID = a.ID
	late.Position = 1
	for _, p := range []client.Page[client.ProjectMapEntry]{
		{Items: []client.ProjectMapEntry{a, foreign}},
		{Items: []client.ProjectMapEntry{a, archived}},
		{Items: []client.ProjectMapEntry{a, sameID}},
		{Items: []client.ProjectMapEntry{b, a}},
		{Items: []client.ProjectMapEntry{a, late}},
		{Items: []client.ProjectMapEntry{a}, Cursor: "original", HasMore: true},
		{Items: []client.ProjectMapEntry{a}, Cursor: " padded", HasMore: true},
		{Items: []client.ProjectMapEntry{a}, HasMore: true},
	} {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := progressResponseClient(t, string(raw))
		if _, err := c.ProjectMapEditorial(t.Context(), client.PageOptions{Limit: 2, Cursor: "original"}); err == nil {
			t.Fatalf("accepted unsafe page %+v", p)
		}
	}
}
