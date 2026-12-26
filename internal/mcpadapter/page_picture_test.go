package mcpadapter_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Hosted connections list the tool only while the setting is on. An agent
// holding an old list, or a local connection, gets a plain answer.
func TestPagePictureToolFollowsTheSettingAndReturnsAnImage(t *testing.T) {
	f, service, _, _, _ := connectorFixture(t)
	image := []byte("\x89PNG\r\n\x1a\nsynthetic")
	asked := 0
	browser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		var wanted struct{ Path string }
		_ = json.NewDecoder(r.Body).Decode(&wanted)
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "ready", "address": wanted.Path, "page_height": 900, "text": "Queue words", "image": base64.StdEncoding.EncodeToString(image)})
	}))
	t.Cleanup(browser.Close)
	pagepicture.Register(f.handler.(*http.ServeMux), f.store, pagepicture.Config{Service: browser.URL, Origin: service.URL}, t.Context())
	bearer := core.NewID("synthetic")
	connectorGrant(t, f, bearer, f.sender, "grant-pictures", []string{"read"}, 200)
	other := connectorNative(t, f, "POST", "/api/v1/projects", f.admin, "", "other-pictures",
		map[string]string{"name": "Other", "repository": "example/other"}, 200)["id"].(string)

	remote := connectorSDK(t, service, bearer, "2026-07-28")
	local := connect(t, adapter(t, profiles(t, map[string]profile.Context{"chosen": {Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}}, credential(t)), "chosen"), "")
	listed := func(session *mcp.ClientSession) bool {
		return slices.ContainsFunc(remoteToolCatalog(t, session), func(tool *mcp.Tool) bool { return tool.Name == "page_picture" })
	}
	page := map[string]any{"page": "reviews"}
	if listed(remote) || !listed(local) {
		t.Fatal("wrong list while the setting is off")
	}
	errorResult(t, call(t, remote, "page_picture", page), "page_pictures_off", bearer)
	errorResult(t, call(t, local, "page_picture", page), "page_pictures_off", bearer)
	if asked != 0 {
		t.Fatal("the browser started while the setting is off")
	}

	pagePicturesOn(t, f)
	if !listed(remote) || !listed(local) {
		t.Fatal("not listed while the setting is on")
	}
	for _, session := range []*mcp.ClientSession{remote, local} {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "page_picture", Arguments: page})
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ Path, Text, State string }
		decodeResult(t, result, &got)
		picture, ok := result.Content[len(result.Content)-1].(*mcp.ImageContent)
		if got.Path != "/projects/"+f.project+"/reviews" || got.Text != "Queue words" || got.State != "ready" || !ok || picture.MIMEType != "image/png" || !slices.Equal(picture.Data, image) {
			t.Fatalf("picture result: %+v", result)
		}
	}
	// The arguments cannot leave the bound project.
	for _, args := range []map[string]any{{"page": "reviews", "project_id": other}, {"page": "/projects/" + other}, {"page": "reviews", "url": "https://example.invalid"}, {"page": "../" + other}, {"page": "https://example.invalid"}, {}} {
		errorResult(t, call(t, remote, "page_picture", args), "invalid_arguments", bearer)
	}
	// A batch would drop the images, so it refuses the tool before any call runs.
	if refused := call(t, remote, "batch", map[string]any{"calls": []any{map[string]any{"tool": "page_picture", "arguments": page}}}); !refused.IsError {
		t.Fatal("batch accepted a page picture")
	}
	// Optional schema strings may be omitted, but explicitly null or empty is invalid.
	for _, session := range []*mcp.ClientSession{remote, local} {
		for _, args := range []map[string]any{
			{"page": "reviews", "size": nil}, {"page": "reviews", "scroll_to": nil}, {"page": nil},
			{"page": "reviews", "size": ""}, {"page": "reviews", "scroll_to": ""},
		} {
			t.Run("invalid optional value", func(t *testing.T) {
				errorResult(t, call(t, session, "page_picture", args), "invalid_arguments", bearer)
			})
		}
	}
	if asked != 2 {
		t.Fatalf("browser asked %d times", asked)
	}
}

func pagePicturesOn(t *testing.T, f *mutationAPI) {
	t.Helper()
	connectorNative(t, f, "PUT", "/api/v1/projects/"+f.project+"/settings/"+settingsmodel.PagePictures, f.admin, "", "pictures-on",
		map[string]any{"scope": "instance", "value": "on", "expected_revision": 0}, 200)
}

func TestRemotePagePicturesDoNotOccupyMessageWaitSlots(t *testing.T) {
	f, service, waitReady, waitDone, _ := connectorFixture(t)
	// Exercise real hosted SDK admission and native dispatch, replacing
	// only the expensive picture endpoint with an inert, held response.
	// The real daemon queue has its own independently tested caller/total cap.
	entered := make(chan struct{}, 9)
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	f.handler.(*http.ServeMux).HandleFunc("GET /api/v1/projects/{project_id}/page-picture", func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(20 * time.Second))
		entered <- struct{}{}
		select {
		case <-release:
			core.WriteJSON(w, http.StatusOK, pagepicturemodel.Picture{
				Path: "/projects/" + f.project + "/reviews", Size: "desktop", State: "ready", PageHeight: 900,
				Text: "Queue words", Image: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nsynthetic")),
				FailedRequests: []string{},
			})
		case <-r.Context().Done():
		}
	})
	pagePicturesOn(t, f)
	sessions := make([]*mcp.ClientSession, 3)
	bearers := make([]string, 3)
	for i := range sessions {
		bearers[i] = core.NewID("synthetic")
		connectorGrant(t, f, bearers[i], f.sender, fmt.Sprintf("picture-pool-%d", i), []string{"read"}, 200)
		sessions[i] = connectorSDK(t, service, bearers[i], "2026-07-28")
	}
	var snapshot client.InboxSnapshot
	decodeResult(t, call(t, sessions[2], "inbox_snapshot", nil), &snapshot)
	pictureCtx, cancelPictures := context.WithCancel(t.Context())
	defer cancelPictures()
	finished := make(chan *mcp.CallToolResult, 8)
	for i := range 8 {
		session := sessions[i%len(sessions)]
		go func() {
			result, _ := session.CallTool(pictureCtx, &mcp.CallToolParams{Name: "page_picture", Arguments: map[string]any{"page": "reviews"}})
			finished <- result
		}()
		select {
		case <-entered:
		case <-finished:
			t.Fatal("picture refused before filling original eight slots")
		case <-time.After(5 * time.Second):
			t.Fatal("picture did not dispatch")
		}
	}
	// The separate picture pool keeps its old ceiling, even though the last
	// credential still has room for one more request at the daemon queue.
	excessCtx, cancelExcess := context.WithTimeout(t.Context(), 3*time.Second)
	excess, err := sessions[2].CallTool(excessCtx, &mcp.CallToolParams{Name: "page_picture", Arguments: map[string]any{"page": "reviews"}})
	cancelExcess()
	if err != nil {
		t.Fatal(err)
	}
	errorResult(t, excess, "overloaded", bearers[2])
	waitCtx, cancelWait := context.WithCancel(t.Context())
	defer cancelWait()
	waitFinished := make(chan *mcp.CallToolResult, 1)
	go func() {
		result, _ := sessions[2].CallTool(waitCtx, &mcp.CallToolParams{Name: "wait_for_messages", Arguments: map[string]any{
			"cursor": snapshot.EventCursor, "wait_seconds": 5,
		}})
		waitFinished <- result
	}()
	select {
	case <-waitReady:
	case result := <-waitFinished:
		t.Fatalf("message wait was refused behind eight pictures: %+v", result)
	case <-time.After(5 * time.Second):
		t.Fatal("message wait did not dispatch behind pictures")
	}
	cancelWait()
	waitConnectorSignal(t, waitDone)
	<-waitFinished
	close(release)
	released = true
	for range 8 {
		if result := <-finished; result == nil || result.IsError {
			t.Fatalf("admitted picture failed after release: %+v", result)
		}
	}
	// A completed picture returns its slot. The formerly refused ninth
	// request now succeeds without waiting for a message slot.
	result, err := sessions[2].CallTool(t.Context(), &mcp.CallToolParams{Name: "page_picture", Arguments: map[string]any{"page": "reviews"}})
	if err != nil || result == nil || result.IsError {
		t.Fatalf("picture slot was not returned: %+v %v", result, err)
	}
}
