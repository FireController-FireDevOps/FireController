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
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

type outageRig struct {
	watch     *outageWatch
	now       time.Time
	up        bool
	online    bool
	chats     []outageChat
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
		o.lookup = func(context.Context) ([]outageChat, error) {
			return slices.Clone(r.chats), r.lookupErr
		}
		o.send = func(_ context.Context, _ *Config, location client.WakeLocation, text string) error {
			if err := r.fail[location.Target]; err != nil {
				return err
			}
			if !strings.Contains(text, "Instance "+o.instance+" ") {
				t.Errorf("missing instance on outage notice: %q", text)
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

func TestOutageNoticeHeldDuringQuietHours(t *testing.T) {
	r, _ := newOutageRig(t)
	quiet := func(end time.Duration) {
		r.watch.config.QuietHours = &QuietHours{Start: "00:00", End: r.now.Add(end).Format("15:04")}
	}
	quiet(time.Hour)
	r.want(t, "service up", 1, "")
	r.up = false
	r.want(t, "quiet hours", 58, "")
	r.want(t, "quiet hours over, still down", 3, bothDown)
	// Quiet hours start during the outage; the end is told after them.
	quiet(time.Hour)
	r.up = true
	r.want(t, "back during quiet hours", 59, "")
	r.want(t, "quiet hours over", 5, bothBack)

	quiet(time.Hour)
	r.up = false
	r.want(t, "an outage within quiet hours", 20, "")
	r.up = true
	r.want(t, "nobody heard of it", 90, "")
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
	var broken atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		role := func(project, id, state string) client.ProjectRoles {
			return client.ProjectRoles{ProjectID: project, Items: []client.ProjectRole{
				{Role: "integrator", WorkerID: worker("f"), State: "held", Revision: 1, UpdatedAt: "2026-12-21T00:00:00Z"},
				{Role: "coordinator", WorkerID: id, State: state, Revision: 1, UpdatedAt: "2026-12-21T00:00:00Z"},
			}}
		}
		auth := r.Header.Get("Authorization")
		if auth != "Bearer good" && r.URL.Path != "/api/v1/instance" && (auth != "Bearer partial" || r.URL.Path == "/api/v1/projects/p2/roles") {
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
			if broken.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			result = role("p5", worker("e"), "held")
		case "projects/p1/workers/" + worker("a") + "/pause", "projects/p2/workers/" + worker("b") + "/pause", "projects/p5/workers/" + worker("e") + "/pause":
			result = client.WorkerPause{WorkerID: strings.Split(r.URL.Path, "/")[6]}
		case "projects/p3/workers/" + worker("c") + "/pause":
			result = client.WorkerPause{WorkerID: worker("c"), Paused: true, Reason: "rest", Revision: 1}
		case "projects/p1/workers/" + worker("a") + "/wake-location", "projects/p2/workers/" + worker("b") + "/wake-location":
			result = client.WakeLocation{WorkerID: strings.Split(r.URL.Path, "/")[6], Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_shared"}}
		case "projects/p5/workers/" + worker("e") + "/wake-location":
			result = client.WakeLocation{WorkerID: worker("e"), Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Host: "pc", Target: "01a1f77b-0000-7000-8000-000000000000"}}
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
	chats, err := coordinatorChats(t.Context(), []profile.Binding{binding("refused"), binding("good"), binding("good")})
	if err != nil || !slices.Equal(chats, want) {
		t.Fatalf("got %+v: %v", chats, err)
	}
	if got, err := coordinatorChats(t.Context(), []profile.Binding{binding("partial"), binding("good")}); err != nil || !slices.Equal(got, want) {
		t.Fatalf("later login failed: %v %v", got, err)
	}
	if _, err := coordinatorChats(t.Context(), []profile.Binding{binding("partial")}); err == nil {
		t.Fatal("used an incomplete list")
	}
	if _, err := coordinatorChats(t.Context(), []profile.Binding{binding("refused")}); err == nil {
		t.Fatal("a refused login looked like a service without coordinators")
	}
	broken.Store(true)
	if _, err := coordinatorChats(t.Context(), []profile.Binding{binding("good")}); err == nil {
		t.Fatal("a half-read list was returned")
	}
}

func TestServiceReady(t *testing.T) {
	var code atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			t.Errorf("asked %s", r.URL.Path)
		}
		w.Header().Set("Location", "/login")
		w.WriteHeader(int(code.Load()))
	}))
	defer server.Close()
	for _, status := range []int{http.StatusOK, http.StatusFound, http.StatusServiceUnavailable} {
		code.Store(int32(status))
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

func TestOutageStartIgnoresOfflineGaps(t *testing.T) {
	r, _ := newOutageRig(t)
	r.up = false
	first := r.now
	r.minutes(t, 1)
	r.online = false
	r.minutes(t, 59)
	r.online = true
	r.minutes(t, 2)
	if !r.watch.state.DownSince.Equal(first) {
		t.Fatalf("got %v, want %v", r.watch.state.DownSince, first)
	}
}

func TestOutageRetriesCheckpointWithoutRepeatingNotice(t *testing.T) {
	r, restart := newOutageRig(t)
	r.minutes(t, 1)
	r.up = false
	r.watch.store.loadErr = errors.New("disk unavailable")
	if r.minutes(t, 3) == "" || !r.watch.unsaved {
		t.Fatal("expected notice with failed save")
	}
	r.watch.store.loadErr = nil
	if r.minutes(t, 1) != "" || r.watch.unsaved {
		t.Fatal("failed to save quietly")
	}
	restart()
	if len(r.watch.state.Told) != 2 || r.minutes(t, 3) != "" {
		t.Fatal("repeated a saved notice")
	}
}

func TestOutageRecoveryRetryDoesNotBackdateNextOutage(t *testing.T) {
	r, restart := newOutageRig(t)
	r.want(t, "healthy", 1, "")
	r.up = false
	r.want(t, "first outage", 3, bothDown)
	r.fail["trig_two"] = errBusy
	r.up = true
	r.want(t, "partial recovery", 2, "one back")
	restart()
	start := r.now
	r.up = false
	r.want(t, "second outage", 3, "one down")
	if !r.watch.state.DownSince.Equal(start) {
		t.Errorf("second outage started %v, want %v", r.watch.state.DownSince, start)
	}
	restart()
	clear(r.fail)
	r.up = true
	r.want(t, "both recoveries", 2, bothBack)
	restart()
	r.want(t, "no repeated notices", 3, "")
}

func TestOutageNoticeQuietHoursBetweenChats(t *testing.T) {
	r, _ := newOutageRig(t)
	r.watch.config.QuietHours = &QuietHours{Start: "22:00", End: "08:00"}
	send := r.watch.send
	r.watch.send = func(ctx context.Context, c *Config, l client.WakeLocation, text string) error {
		err := send(ctx, c, l, text)
		r.now = r.now.Add(time.Minute)
		return err
	}
	r.want(t, "remember chats", 1, "")
	r.now = time.Date(2026, 12, 23, 21, 57, 0, 0, time.UTC)
	r.up = false
	r.want(t, "only first before quiet hours", 3, "one down")
	r.want(t, "second stays pending", 1, "")
	r.now = time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	r.want(t, "second after quiet hours", 1, "trig_two down")
	r.up = true
	r.now = time.Date(2026, 12, 24, 21, 58, 0, 0, time.UTC)
	r.want(t, "only first recovery", 2, "one back")
	r.want(t, "second recovery stays pending", 1, "")
	r.now = time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	r.want(t, "only second recovery", 1, "trig_two back")
	r.want(t, "no repeat", 1, "")
}
