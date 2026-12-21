package webui

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

func buildFixture() fstest.MapFS {
	return fstest.MapFS{
		"index.html":                {Data: []byte(`<script type="module" crossorigin src="/assets/index-Ab12_c-D.js"></script><link rel="stylesheet" href="/assets/index-0123abcd.css">`)},
		"assets/index-Ab12_c-D.js":  {Data: []byte(`console.log("public");`)},
		"assets/index-0123abcd.css": {Data: []byte(`body{color:red}`)},
	}
}
func TestBrowserBuildPublicIdentityAndMethods(t *testing.T) {
	files := buildFixture()
	get := request(t, handlerFS(files, nil), http.MethodGet, "/browser-build.json")
	if get.Code != http.StatusOK || get.Header().Get("Cache-Control") != "no-store" || get.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("invalid manifest headers: %d %v", get.Code, get.Header())
	}
	var value struct {
		Version int      `json:"version"`
		Assets  []string `json:"assets"`
	}
	if err := json.Unmarshal(get.Body.Bytes(), &value); err != nil || value.Version != 1 || len(value.Assets) != 2 || value.Assets[0] != "/assets/index-0123abcd.css" || value.Assets[1] != "/assets/index-Ab12_c-D.js" {
		t.Fatalf("unexpected public manifest: %s", get.Body.String())
	}
	head := request(t, handlerFS(files, nil), http.MethodHead, "/browser-build.json")
	if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != get.Header().Get("Content-Length") {
		t.Fatal("HEAD differs from GET")
	}
	assertJSONError(t, request(t, handlerFS(files, nil), http.MethodPost, "/browser-build.json"), http.StatusMethodNotAllowed, "method_not_allowed")
	// A backend-only deployment has exactly this same frontend identity.
	again, err := browserBuild(buildFixture())
	if err != nil || string(again) != get.Body.String() {
		t.Fatal("unchanged assets changed build identity")
	}
	files["index.html"].Data = []byte(strings.ReplaceAll(string(files["index.html"].Data), "0123abcd", "9876abcd"))
	files["assets/index-9876abcd.css"] = &fstest.MapFile{Data: []byte(`body{color:blue}`)}
	changed, err := browserBuild(files)
	if err != nil || string(changed) == string(again) {
		t.Fatal("CSS deployment did not change identity")
	}
}
func TestBrowserBuildRejectsIncompleteOrUnsafeRollouts(t *testing.T) {
	cases := []string{
		``, `<script type="module" src="/assets/index-Ab12_c-D.js"></script>`,
		`<script type="module" src="https://external.test/assets/index-Ab12_c-D.js"></script><link rel="stylesheet" href="/assets/index-0123abcd.css">`,
		`<script type="module" src="/assets/index-Ab12_c-D.js"></script><link rel="stylesheet" href="/assets/missing-0123abcd.css">`,
		`<script type="module" src="/assets/index-Ab12_c-D.js" src="/assets/index-Ab12_c-D.js"></script><link rel="stylesheet" href="/assets/index-0123abcd.css">`,
	}
	for _, index := range cases {
		files := buildFixture()
		files["index.html"].Data = []byte(index)
		assertJSONError(t, request(t, handlerFS(files, nil), http.MethodGet, "/browser-build.json"), http.StatusServiceUnavailable, "browser_unavailable")
	}
	for _, missing := range []string{"index.html", "assets/index-Ab12_c-D.js", "assets/index-0123abcd.css"} {
		files := buildFixture()
		delete(files, missing)
		if _, err := browserBuild(files); err == nil {
			t.Fatalf("missing %s accepted", missing)
		}
	}
	files := buildFixture()
	files["assets/index-Ab12_c-D.js"].Data = nil
	if _, err := browserBuild(files); err == nil {
		t.Fatal("empty asset accepted")
	}
	files = buildFixture()
	files["assets/index-Ab12_c-D.js"].Mode = fs.ModeDir
	if _, err := browserBuild(files); err == nil {
		t.Fatal("nonregular asset accepted")
	}
}
func TestEmbeddedBrowserBuildMatchesEntrypoints(t *testing.T) {
	if _, err := assets.Open("assets/index.html"); err != nil {
		t.Skip("compiled browser is not embedded")
	}
	result := request(t, Handler(nil), http.MethodGet, "/browser-build.json")
	if result.Code != 200 {
		t.Fatalf("embedded build manifest unavailable: %s", result.Body.String())
	}
}

func TestPublishedShellServesItsExactWebManifest(t *testing.T) {
	files := buildFixture()
	const manifest = `{"name":"FireController","icons":[]}`
	files["assets/site.webmanifest"] = &fstest.MapFile{Data: []byte(manifest)}
	files["assets/other.webmanifest"] = &fstest.MapFile{Data: []byte(manifest)}
	handler := handlerFS(files, nil)
	found := request(t, handler, http.MethodGet, "/assets/site.webmanifest")
	if found.Code != http.StatusOK || found.Header().Get("Content-Type") != "application/manifest+json" ||
		found.Header().Get("Cache-Control") != "no-store" || found.Body.String() != manifest {
		t.Fatalf("incorrect shell manifest: code=%d content-type=%q", found.Code, found.Header().Get("Content-Type"))
	}
	head := request(t, handler, http.MethodHead, "/assets/site.webmanifest")
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Fatalf("incorrect HEAD shell manifest: code=%d size=%d", head.Code, head.Body.Len())
	}
	assertJSONError(t, request(t, handler, http.MethodGet, "/assets/other.webmanifest"), http.StatusNotFound, "not_found")
}
