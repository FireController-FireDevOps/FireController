package mcpadapter_test

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/pagepicture"
	"github.com/benhook1013/FireController/internal/profile"
)

// Hosted connections list the tool only while the setting is on. An agent
// holding an old list, or a local connection, gets a plain answer.
func TestPagePictureToolConfiguredReturnsAnImage(t *testing.T) {
	f, service, _, _, _ := connectorFixtureWithWriteTimeout(t, 2*time.Second, true)
	image := []byte("\x89PNG\r\n\x1a\nsynthetic")
	asked := 0
	browser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "ready", "page_height": 900, "text": "Queue words", "image": base64.StdEncoding.EncodeToString(image)})
	}))
	t.Cleanup(browser.Close)
	pagepicture.Register(f.handler.(*http.ServeMux), f.store, pagepicture.Config{Enabled: true, Service: browser.URL, Origin: service.URL}, t.Context())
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
	// The arguments cannot name a project or an address.
	for _, args := range []map[string]any{{"page": "reviews", "project_id": other}, {"page": "/projects/" + other}, {"page": "reviews", "url": "https://example.invalid"}, {"page": "job"}} {
		errorResult(t, call(t, remote, "page_picture", args), "invalid_arguments", bearer)
	}
	// Optional schema strings may be omitted, but explicitly null or empty is invalid.
	for _, session := range []*mcp.ClientSession{remote, local} {
		for _, args := range []map[string]any{
			{"page": "reviews", "size": nil}, {"page": "reviews", "id": nil}, {"page": nil},
			{"page": "reviews", "size": ""}, {"page": "reviews", "id": ""},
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

func TestPagePictureDisabledOnHostedCatalogAndNativeRoute(t *testing.T) {
	f, service, _, _, _ := connectorFixture(t)
	pagepicture.Register(f.handler.(*http.ServeMux), f.store, pagepicture.Config{}, t.Context())
	bearer := core.NewID("synthetic")
	connectorGrant(t, f, bearer, f.sender, "disabled-pictures", []string{"read"}, 200)
	remote := connectorSDK(t, service, bearer, "2026-07-28")
	if slices.ContainsFunc(remoteToolCatalog(t, remote), func(tool *mcp.Tool) bool { return tool.Name == "page_picture" }) {
		t.Fatal("disabled page picture listed")
	}
	errorResult(t, call(t, remote, "page_picture", map[string]any{"page": "reviews"}), "page_pictures_off", bearer)
}
