package pagepicture

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
)

const site = "http://127.0.0.1:9"

type fixture struct {
	store   *core.Store
	mux     *http.ServeMux
	handler *handler
	// asked receives each capture request; reply answers it.
	asked chan map[string]any
	reply chan int
	// stop ends the daemon's lifetime.
	stop context.CancelFunc
}

// setup gives "agent" read access to project-a only, as a connector bound to
// its worker, and turns the setting on.
func setup(t *testing.T) *fixture {
	t.Helper()
	store, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	sum := sha256.Sum256([]byte(agentToken))
	for _, statement := range []string{
		`INSERT INTO projects VALUES('project-a','A',1,'synthetic/a'),('project-b','B',2,'synthetic/b')`,
		`INSERT INTO workers VALUES('project-a','worker','Worker'),('project-a','other','Other'),('project-b','worker','Worker')`,
		`INSERT INTO credentials VALUES('agent','agent-principal','` + hex.EncodeToString(sum[:]) + `',0,0)`,
		`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('agent','project-a',1,1,0)`,
		`INSERT INTO connector_credentials VALUES('agent','project-a','worker')`,
	} {
		if _, err := store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	// Further keys with the same access, for the line's per-key limit.
	for i := range 3 {
		id := fmt.Sprint("agent-", i)
		sum := sha256.Sum256([]byte(agentToken + id))
		if _, err := store.DB().Exec(`INSERT INTO credentials VALUES(?,?,?,0,0)`, id, id, hex.EncodeToString(sum[:])); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,'project-a',1,0,0)`, id); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{store: store, mux: http.NewServeMux(), asked: make(chan map[string]any, 32), reply: make(chan int, 32)}
	browser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.asked <- body
		select {
		case status := <-f.reply:
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "ready", "text": "words", "image": base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nrest"))})
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(browser.Close)
	lifetime, stop := context.WithCancel(t.Context())
	f.stop = stop
	t.Cleanup(stop)
	f.handler = &handler{lifetime: lifetime, callers: make(map[string]int), store: store, config: Config{Enabled: true, Service: browser.URL, Origin: site}, wait: 5 * time.Second, client: browser.Client()}
	f.handler.register(f.mux)
	return f
}

const agentToken = "synthetic-agent-token-1234567890123456"

func (f *fixture) get(ctx context.Context, project, worker, query string) *httptest.ResponseRecorder {
	return f.getAs(ctx, agentToken, project, worker, query)
}

func (f *fixture) getAs(ctx context.Context, token, project, worker, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+project+"/page-picture?"+query, nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-FC-Worker", worker)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func code(t *testing.T, w *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), `"`+want+`"`) {
		t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, want)
	}
}

const jobsPage = "page=jobs&size=desktop"

func TestAgentGetsOnlyPagesItCanAlreadyRead(t *testing.T) {
	f := setup(t)
	f.reply <- 200
	w := f.get(t.Context(), "project-a", "worker", "page=job&id=job_1&size=phone")
	var picture pagepicturemodel.Picture
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &picture) != nil || picture.Path != "/projects/project-a/jobs/job_1" || picture.Text != "words" || len(picture.Image) == 0 {
		t.Fatalf("picture: %d %s", w.Code, w.Body)
	}
	asked := <-f.asked
	if asked["origin"] != site || asked["path"] != picture.Path || asked["size"] != "phone" || strings.Contains(fmt.Sprint(asked["cookie_value"]), agentToken) {
		t.Fatalf("browser was asked for %v", asked)
	}

	// Refused before the browser is asked for anything.
	code(t, f.get(t.Context(), "project-b", "worker", jobsPage), 403, "forbidden")
	code(t, f.get(t.Context(), "project-a", "other", jobsPage), 403, "forbidden")
	for _, query := range []string{"page=job&size=desktop", "page=job&id=../../project-b&size=desktop", "page=https://example.invalid&size=desktop", "page=jobs&size=desktop&url=https://example.invalid", ""} {
		code(t, f.get(t.Context(), "project-a", "worker", query), 400, "validation_failed")
	}
	if len(f.asked) != 0 {
		t.Fatal("a refused request reached the browser")
	}

	// Access that ends while the browser works gets no picture.
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- f.get(t.Context(), "project-a", "worker", jobsPage) }()
	<-f.asked
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_read=0,can_write=0 WHERE credential_id='agent'`); err != nil {
		t.Fatal(err)
	}
	f.reply <- 200
	code(t, <-done, 401, "unauthorized")
}

func TestPictureResolvesAuthorizedRetainedProjectHandleAndBindsExactID(t *testing.T) {
	f := setup(t)
	const retained = "legacy.project,one:old"
	for _, statement := range []string{
		`INSERT INTO projects VALUES('` + retained + `','Retained',3,'synthetic/legacy')`,
		`INSERT INTO project_handles VALUES('` + retained + `','legacy-project')`,
		`INSERT INTO workers VALUES('` + retained + `','worker','Worker')`,
		`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('agent-0','` + retained + `',1,0,0)`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	// A handle cannot lend this separate project to the original connector credential.
	code(t, f.get(t.Context(), "legacy-project", "worker", jobsPage), 403, "forbidden")
	f.reply <- 200
	response := f.getAs(t.Context(), agentToken+"agent-0", "legacy-project", "worker", jobsPage)
	var picture pagepicturemodel.Picture
	want := "/projects/" + url.PathEscape(retained)
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &picture) != nil || picture.Path != want {
		t.Fatalf("retained picture: %d %s", response.Code, response.Body)
	}
	asked := <-f.asked
	if asked["project_id"] != retained || asked["path"] != want {
		t.Fatalf("wrong retained project binding: %v", asked)
	}
}

func TestOffUnavailableAndFailedAnswers(t *testing.T) {
	f := setup(t)
	f.reply <- 502
	code(t, f.get(t.Context(), "project-a", "worker", jobsPage), 502, pagepicturemodel.CodeFailed)
	<-f.asked
	f.handler.config.Enabled = false
	code(t, f.get(t.Context(), "project-a", "worker", jobsPage), 409, pagepicturemodel.CodeOff)
	f.handler.config = Config{Enabled: true}
	code(t, f.get(t.Context(), "project-a", "worker", jobsPage), 503, pagepicturemodel.CodeUnavailable)
	if len(f.asked) != 0 {
		t.Fatal("the browser was asked while pictures were off")
	}
}

func (f *fixture) queued() int {
	f.handler.mu.Lock()
	defer f.handler.mu.Unlock()
	return len(f.handler.queue)
}

func (f *fixture) awaitQueued(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); f.queued() != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("queue never reached %d (got %d)", n, f.queued())
		}
	}
}

func TestRequestsTakeTurnsAndTheLineIsBounded(t *testing.T) {
	f := setup(t)
	type answer struct {
		page string
		w    *httptest.ResponseRecorder
	}
	done := make(chan answer, 32)
	ask := func(agent int, page string) {
		held := f.queued()
		go func() {
			done <- answer{page, f.getAs(t.Context(), fmt.Sprint(agentToken, "agent-", agent), "project-a", "worker", "page="+page+"&size=desktop")}
		}()
		// The queue insertion is the actual FIFO admission point.
		f.awaitQueued(t, held+1)
	}
	pages := []string{"delivery", "settings", "jobs", "changes", "health", "workers", "notes", "inbox", "reviews"}
	for i, page := range pages {
		if i == callerLimit { // The first key has its share; others still fit.
			code(t, f.getAs(t.Context(), agentToken+"agent-0", "project-a", "worker", jobsPage), 429, pagepicturemodel.CodeBusy)
		}
		ask(i/callerLimit, page)
	}
	code(t, f.get(t.Context(), "project-a", "worker", jobsPage), 429, pagepicturemodel.CodeBusy)
	for i, page := range pages {
		if len(f.asked) > 1 {
			t.Fatal("two pictures at once")
		}
		request := <-f.asked
		expectedPath, ok := (pagepicturemodel.Request{Page: page, Size: "desktop"}).Path("project-a")
		if !ok || request["path"] != expectedPath {
			t.Fatalf("capture %d received %v, want %s", i, request["path"], page)
		}
		status := 200
		if i == 1 {
			status = 502 // A failed picture does not stop the line.
		}
		f.reply <- status
		if got := <-done; got.page != page || got.w.Code != status {
			t.Fatalf("turn %d went to %s (%d), want %s", i, got.page, got.w.Code, page)
		}
	}

	// A wait that would outlast the tool's time gets a busy answer.
	f.handler.wait = 30 * time.Millisecond
	holder := f.handler.join("test-holder")
	defer f.handler.leave(holder)
	code(t, f.get(t.Context(), "project-a", "worker", jobsPage), 429, pagepicturemodel.CodeBusy)
	if len(f.asked) != 0 {
		t.Fatal("a request that gave up reached the browser")
	}
}

func TestPictureAdmissionGrantsOnlyTheFirstQueuedTurn(t *testing.T) {
	h := &handler{callers: make(map[string]int)}
	first := h.join("first")
	middle := h.join("middle")
	last := h.join("last")
	if first == nil || middle == nil || last == nil {
		t.Fatal("admission unexpectedly refused")
	}
	// The first admitted request has not yet attempted to read its ready
	// channel; a later request cannot steal its turn.
	select {
	case <-last.ready:
		t.Fatal("later admission obtained the first turn")
	default:
	}
	h.leave(middle)
	select {
	case <-last.ready:
		t.Fatal("canceling a queued request released the held turn")
	default:
	}
	select {
	case <-first.ready:
	default:
		t.Fatal("first admission was not granted its turn")
	}
	h.leave(first)
	select {
	case <-last.ready:
	default:
		t.Fatal("next live admission did not receive its turn")
	}
	h.leave(last)
	if len(h.queue) != 0 || len(h.callers) != 0 {
		t.Fatal("queue or caller slots leaked")
	}
}

func TestCanceledQueuedPictureDoesNotBlockTheNextAdmission(t *testing.T) {
	f := setup(t)
	done := make(chan *httptest.ResponseRecorder, 3)
	ask := func(ctx context.Context, page string) {
		go func() { done <- f.get(ctx, "project-a", "worker", "page="+page+"&size=desktop") }()
	}
	ask(t.Context(), "jobs")
	<-f.asked
	canceled, cancel := context.WithCancel(t.Context())
	defer cancel()
	ask(canceled, "notes")
	f.awaitQueued(t, 2)
	ask(t.Context(), "reviews")
	f.awaitQueued(t, 3)
	cancel()
	code(t, <-done, 429, pagepicturemodel.CodeBusy)
	f.awaitQueued(t, 2)
	// Its per-caller slot was released; a new request can join behind reviews.
	ask(t.Context(), "inbox")
	f.awaitQueued(t, 3)
	f.reply <- 200
	if got := <-done; got.Code != 200 {
		t.Fatalf("holder failed: %d %s", got.Code, got.Body)
	}
	for _, page := range []string{"reviews", "inbox"} {
		if got := <-f.asked; got["path"] != "/projects/project-a/"+page {
			t.Fatalf("capture %v, want %s", got["path"], page)
		}
		f.reply <- 200
		if got := <-done; got.Code != 200 {
			t.Fatalf("capture failed: %d %s", got.Code, got.Body)
		}
	}
	f.awaitQueued(t, 0)
}

// Turning the setting off, or stopping the daemon, also ends requests that are
// already waiting; a stop ends the picture being taken too.
func TestWaitingRequestsEndWithTheDaemon(t *testing.T) {
	f := setup(t)
	done := make(chan *httptest.ResponseRecorder, 2)
	ask := func() { done <- f.get(t.Context(), "project-a", "worker", jobsPage) }

	go ask()
	<-f.asked
	go ask()
	f.awaitQueued(t, 2)
	f.stop()
	for range 2 {
		select {
		case w := <-done:
			if w.Code == 200 {
				t.Fatal("a stopped daemon returned a picture")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a picture outlived the daemon")
		}
	}
	if len(f.asked) != 0 {
		t.Fatal("the browser was asked after the daemon stopped")
	}
}

func TestConfigNamesOneSite(t *testing.T) {
	for _, tc := range []struct {
		config Config
		ok     bool
	}{
		{Config{}, true}, {Config{true, "http://pictures:8090", "https://fc.example.net"}, true}, {Config{true, "http://pictures:8090", "http://127.0.0.1:8081"}, true},
		{Config{true, "http://pictures:8090", ""}, false}, {Config{true, "", "https://fc.example.net"}, false}, {Config{true, "http://pictures:8090/x", "https://fc.example.net"}, false},
		{Config{true, "http://pictures:8090?", "https://fc.example.net"}, false},
		{Config{true, "http://pictures:8090#", "https://fc.example.net"}, false},
		{Config{true, "http://pictures:8090", "http://fc.example.net"}, false}, {Config{true, "http://pictures:8090", "https://fc.example.net/"}, false},
	} {
		if err := tc.config.Validate(); (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc.config, err)
		}
	}
}

func TestConfigRequiresDialableServicePort(t *testing.T) {
	for _, tc := range []struct {
		service string
		ok      bool
	}{
		{"http://pictures", true}, {"https://pictures:443", true},
		{"http://pictures:1", true}, {"http://pictures:65535", true},
		{"http://pictures:08090", true}, {"http://[::1]:8090", true},
		{"http://pictures:0", false}, {"http://pictures:65536", false},
		{"http://[::1]:65536", false}, {"http://pictures:999999999999", false},
		{"http://pictures:bad", false},
	} {
		t.Run(tc.service, func(t *testing.T) {
			cfg := Config{Enabled: true, Service: tc.service, Origin: "https://fc.example.net"}
			if err := cfg.Validate(); (err == nil) != tc.ok {
				t.Errorf("service %q: %v, want accepted=%v", tc.service, err, tc.ok)
			}
		})
	}
}

func TestConfigRequiresBrowserSerializedSitePort(t *testing.T) {
	for _, tc := range []struct {
		origin string
		ok     bool
	}{
		{"https://fc.example.net", true}, {"https://fc.example.net:8443", true}, {"https://fc.example.net:80", true},
		{"https://fc.example.net:65535", true}, {"http://localhost", true}, {"http://127.0.0.1:8081", true}, {"http://[::1]:443", true},
		{"https://fc.example.net:443", false}, {"https://fc.example.net:0443", false},
		{"http://localhost:80", false}, {"http://127.0.0.1:80", false}, {"http://[::1]:080", false},
		{"https://fc.example.net:08443", false}, {"https://fc.example.net:65536", false}, {"https://fc.example.net:", false}, {"http://[::1]:", false},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			cfg := Config{Enabled: true, Service: "http://pictures:8090", Origin: tc.origin}
			if err := cfg.Validate(); (err == nil) != tc.ok {
				t.Errorf("origin %q: %v, want accepted=%v", tc.origin, err, tc.ok)
			}
		})
	}
}

func TestConfigRequiresBrowserSerializedSiteHost(t *testing.T) {
	for _, tc := range []struct {
		origin string
		ok     bool
	}{
		{"https://fc.example.net", true},
		{"https://fc.example.net.", true},
		{"https://xn--bcher-kva.example", true},
		{"https://127.0.0.2", true},
		{"https://192.0.2.42:8443", true},
		{"https://[2001:db8::1]", true},
		{"https://[::ffff:7f00:1]", true},
		{"https://[1::2:0:0:3:4]", true},
		{"http://localhost", true},
		{"http://127.0.0.1:8081", true},
		{"http://[::1]:443", true},
		{"https://FC.example.net", false},
		{"https://bücher.example", false},
		{"https://XN--BCHER-KVA.example", false},
		{"https://127.1", false},
		{"https://0177.0.0.1", false},
		{"https://0x7f000001", false},
		{"https://2130706433", false},
		{"https://127.0.0.1.", false},
		{"https://foo.42", false},
		{"https://[2001:DB8::1]", false},
		{"https://[2001:db8:0:0:0:0:0:1]", false},
		{"https://[::ffff:127.0.0.1]", false},
		{"https://[1:0:0:2::3:4]", false},
		{"https://[fe80::1%25eth0]", false},
		{"https://[example.net]", false},
		{"http://127.0.0.2", false},
		{"http://127.12.1.2:8081", false},
		{"http://LOCALHOST", false},
		{"http://localhost.", false},
		{"http://[0:0:0:0:0:0:0:1]", false},
		{"http://[::ffff:7f00:1]", false},
		{"http://fc.example.net", false},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			cfg := Config{Enabled: true, Service: "http://pictures:8090", Origin: tc.origin}
			if err := cfg.Validate(); (err == nil) != tc.ok {
				t.Errorf("origin %q: %v, want accepted=%v", tc.origin, err, tc.ok)
			}
		})
	}
}
