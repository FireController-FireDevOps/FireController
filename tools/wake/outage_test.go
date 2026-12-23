package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

type outageRig struct {
	watch     *outageWatch
	now       time.Time
	up        bool
	online    bool
	chats     []outageChat
	quiet     time.Time
	lookupErr error
	fail      map[string]error
	sent      []string
}

func newOutageRig(t *testing.T) (*outageRig, func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cursors.json")
	r := &outageRig{
		now: time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC), up: true, online: true, fail: map[string]error{},
		chats: []outageChat{{Kind: "codex", Host: "pc", Target: "one"}, {Kind: "routine", Target: "trig_two"}},
	}
	restart := func() {
		store := openCursorStore(path)
		o := &outageWatch{config: &Config{Host: "pc", OutageMinutes: 3}, instance: "instance", store: store, gaveUp: map[outageChat]bool{}}
		_ = json.Unmarshal([]byte(store.get(o.key())), &o.state)
		o.now = func() time.Time { return r.now }
		o.ready = func(context.Context) bool { return r.up }
		o.online = func(context.Context) bool { return r.online }
		o.lookup = func(context.Context) ([]outageChat, time.Time, error) {
			return slices.Clone(r.chats), r.quiet, r.lookupErr
		}
		o.send = func(_ context.Context, _ *Config, location client.WakeLocation, text string) error {
			if err := r.fail[location.Target]; err != nil {
				return err
			}
			what := "down"
			if strings.Contains(text, "FireController is back.") {
				what = "back"
			}
			r.sent = append(r.sent, location.Target+" "+what)
			return nil
		}
		r.watch = o
	}
	restart()
	return r, restart
}

// minutes runs that many checks and returns what they sent.
func (r *outageRig) minutes(t *testing.T, n int) string {
	t.Helper()
	r.sent = nil
	for range n {
		r.watch.check(t.Context())
		r.now = r.now.Add(time.Minute)
	}
	slices.Sort(r.sent)
	return strings.Join(r.sent, ", ")
}

func (r *outageRig) want(t *testing.T, step string, minutes int, want string) {
	t.Helper()
	if got := r.minutes(t, minutes); got != want {
		t.Fatalf("%s: sent %q, want %q", step, got, want)
	}
}

const (
	bothDown = "one down, trig_two down"
	bothBack = "one back, trig_two back"
)

func TestOutageNoticeTellsEachCoordinatorOnceDownAndOnceBack(t *testing.T) {
	r, restart := newOutageRig(t)
	r.want(t, "service up", 2, "")
	r.up = false
	r.want(t, "a deploy", 2, "")
	r.up = true
	r.want(t, "after the deploy", 1, "")
	r.up = false
	r.want(t, "before the limit", 2, "")
	r.want(t, "at the limit", 1, bothDown)
	r.want(t, "still down", 30, "")
	restart()
	r.want(t, "still down after a helper restart", 30, "")
	r.up = true
	r.want(t, "one good answer", 1, "")
	r.up = false
	r.want(t, "down again at once", 5, "")
	r.up = true
	r.want(t, "back", 2, bothBack)
	r.want(t, "still up", 10, "")
	r.up = false
	r.want(t, "a later outage", 5, bothDown)
	restart()
	r.up = true
	r.want(t, "back after a helper restart", 5, bothBack)
}

func TestOutageNoticeIgnoresThisMachineBeingOffline(t *testing.T) {
	r, _ := newOutageRig(t)
	r.want(t, "service up", 1, "")
	r.up, r.online = false, false
	r.want(t, "offline", 60, "")
	r.online = true
	r.want(t, "back online, service still answering slowly", 2, "")
	r.up = true
	r.want(t, "service up again", 5, "")
}

func TestOutageNoticeHeldWhileQuiet(t *testing.T) {
	r, _ := newOutageRig(t)
	r.quiet = r.now.Add(time.Hour)
	r.want(t, "service up", 1, "")
	r.up = false
	r.want(t, "quiet time", 58, "")
	r.want(t, "quiet time over, still down", 3, bothDown)
	// Quiet time starts during the outage; the end is told after it.
	r.quiet, r.up = r.now.Add(time.Hour), true
	r.want(t, "back during quiet time", 59, "")
	r.want(t, "quiet time over", 5, bothBack)

	r.quiet = r.now.Add(time.Hour)
	r.want(t, "quiet again", 6, "")
	r.up = false
	r.want(t, "an outage within quiet time", 20, "")
	r.up, r.quiet = true, time.Time{}
	r.want(t, "nobody heard of it", 90, "")

	r.watch.config.QuietHours = &QuietHours{Start: "00:00", End: "23:59"}
	r.up = false
	r.want(t, "local quiet hours", 10, "")
}

func TestOutageNoticeRetriesAndDropsChats(t *testing.T) {
	r, _ := newOutageRig(t)
	r.want(t, "service up", 1, "")
	r.fail["one"] = errBusy
	r.fail["trig_two"] = fmt.Errorf("%w: rejected", errPermanent)
	r.up = false
	r.want(t, "one busy, one refused", 5, "")
	clear(r.fail)
	r.want(t, "only the busy one is tried again", 5, "one down")
	r.up, r.lookupErr = true, errors.New("not ready")
	r.want(t, "the chats can't be read yet", 5, "")
	r.lookupErr = nil
	r.want(t, "back", 5, "one back")

	r.up = false
	r.want(t, "a new outage tries every chat", 3, bothDown)
	r.up, r.chats = true, r.chats[1:] // the first coordinator was paused since
	r.want(t, "back, one paused", 3, "trig_two back")
	if len(r.watch.state.Told) != 0 || !r.watch.state.DownSince.IsZero() {
		t.Fatalf("outage left open: %+v", r.watch.state)
	}
}

func TestCoordinatorChats(t *testing.T) {
	worker := func(c string) string { return "worker_" + strings.Repeat(c, 32) }
	quiet := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
	broken := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		role := func(project, id, state string) client.ProjectRoles {
			return client.ProjectRoles{ProjectID: project, Items: []client.ProjectRole{
				{Role: "integrator", WorkerID: worker("f"), State: "held", Revision: 1},
				{Role: "coordinator", WorkerID: id, State: state, Revision: 1},
			}}
		}
		if r.Header.Get("Authorization") != "Bearer good" && r.URL.Path != "/api/v1/instance" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"No."},"request_id":"request_test"}`))
			return
		}
		var result any
		switch strings.TrimPrefix(r.URL.Path, "/api/v1/") {
		case "instance":
			result = map[string]string{"instance_id": "instance"}
		case "projects":
			var list client.ProjectList
			for _, id := range []string{"p1", "p2", "p3", "p4", "p5"} {
				list.Items = append(list.Items, client.ProjectSummary{ID: id, Handle: id, Name: id})
			}
			result = list
		case "projects/p1/roles":
			result = role("p1", worker("a"), "held")
		case "projects/p2/roles": // shares the first one's chat
			result = role("p2", worker("b"), "held")
		case "projects/p3/roles": // paused
			result = role("p3", worker("c"), "held")
		case "projects/p4/roles":
			result = role("p4", worker("d"), "vacant_holder_retired")
		case "projects/p5/roles":
			if broken {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			result = role("p5", worker("e"), "held")
		case "projects/p1/workers/" + worker("a") + "/pause", "projects/p2/workers/" + worker("b") + "/pause", "projects/p5/workers/" + worker("e") + "/pause":
			result = client.WorkerPause{WorkerID: strings.Split(r.URL.Path, "/")[6]}
		case "projects/p3/workers/" + worker("c") + "/pause":
			result = client.WorkerPause{WorkerID: worker("c"), Paused: true, Reason: "rest", Revision: 1}
		case "projects/p1/workers/" + worker("a") + "/wake-location", "projects/p2/workers/" + worker("b") + "/wake-location":
			result = client.WakeLocation{WorkerID: strings.Split(r.URL.Path, "/")[6], Revision: 1, Kind: "routine", Target: "trig_shared"}
		case "projects/p5/workers/" + worker("e") + "/wake-location":
			result = client.WakeLocation{WorkerID: worker("e"), Revision: 1, Kind: "codex", Host: "pc", Target: "01a1f77b-0000-7000-8000-000000000000"}
		case "projects/p1/settings/" + settingsmodel.QuietUntil:
			desc, _ := settingsmodel.Lookup(settingsmodel.QuietUntil)
			value := quiet.Format(time.RFC3339)
			result = settingsmodel.Detail{Descriptor: desc, Value: value, Scope: "instance", Instance: settingsmodel.ScopeValue{Value: value, Revision: 1}}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer server.Close()
	binding := func(token string) profile.Binding {
		file := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		return profile.Binding{CredentialFile: file, Context: profile.Context{Profile: "test", ServerURL: server.URL, InstanceID: "instance", ProjectID: "p1", WorkerID: worker("a")}}
	}
	want := []outageChat{{Kind: "codex", Host: "pc", Target: "01a1f77b-0000-7000-8000-000000000000"}, {Kind: "routine", Target: "trig_shared"}}
	chats, until, err := coordinatorChats(t.Context(), []profile.Binding{binding("refused"), binding("good"), binding("good")})
	if err != nil || !slices.Equal(chats, want) || !until.Equal(quiet) {
		t.Fatalf("got %+v until %v: %v", chats, until, err)
	}
	if _, _, err := coordinatorChats(t.Context(), []profile.Binding{binding("refused")}); err == nil {
		t.Fatal("a refused login looked like a service without coordinators")
	}
	broken = true
	if _, _, err := coordinatorChats(t.Context(), []profile.Binding{binding("good")}); err == nil {
		t.Fatal("a half-read list was returned")
	}
}

func TestServiceReady(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("asked %s", r.URL.Path)
		}
		w.Header().Set("Location", "/login")
		w.WriteHeader(status)
	}))
	defer server.Close()
	for _, status = range []int{http.StatusOK, http.StatusFound, http.StatusServiceUnavailable} {
		if got := serviceReady(t.Context(), server.URL); got != (status == http.StatusOK) {
			t.Errorf("status %d: ready %v", status, got)
		}
		if !answers(t.Context(), server.URL+"/readyz") {
			t.Errorf("status %d: not an answer", status)
		}
	}
	server.Close()
	if serviceReady(t.Context(), server.URL) || answers(t.Context(), server.URL) {
		t.Error("a closed server answered")
	}
}
