package main

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestQuietUntil(t *testing.T) {
	day := func(h, m int) time.Time { return time.Date(2026, 12, 4, h, m, 0, 0, time.UTC) }
	overnight := &Config{QuietHours: &QuietHours{Start: "23:00", End: "07:30"}}
	daytime := &Config{QuietHours: &QuietHours{Start: "12:00", End: "13:00"}}
	for _, tc := range []struct {
		name   string
		config *Config
		now    time.Time
		want   time.Time
	}{
		{"before overnight start", overnight, day(22, 59), time.Time{}},
		{"after overnight start", overnight, day(23, 30), time.Date(2026, 12, 5, 7, 30, 0, 0, time.UTC)},
		{"after midnight", overnight, day(3, 0), day(7, 30)},
		{"overnight end is awake", overnight, day(7, 30), time.Time{}},
		{"inside daytime window", daytime, day(12, 15), day(13, 0)},
		{"none configured", &Config{}, day(3, 0), time.Time{}},
	} {
		if got := tc.config.quietUntil(tc.now); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestNotifierCoalescesAndSpacesWakes(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	config := &Config{SettleSeconds: 10, MinIntervalSeconds: 120}
	n := newNotifier(config, &Worker{Name: "w"}, nil)
	n.now = func() time.Time { return now }

	if _, ok := n.due(true); ok {
		t.Fatal("nothing pending yet")
	}
	n.signal(1, 0)
	now = now.Add(8 * time.Second)
	n.signal(1, 1) // burst extends the settle window
	if wait, _ := n.due(true); wait != 10*time.Second {
		t.Fatalf("settle wait = %v, want 10s", wait)
	}
	now = now.Add(20 * time.Second)
	n.signal(0, 1) // a steady trickle is capped at 3x settle from the first signal
	if wait, _ := n.due(true); wait != 2*time.Second {
		t.Fatalf("capped wait = %v, want 2s", wait)
	}
	batch := n.take()
	if batch.messages != 2 || batch.jobs != 2 {
		t.Fatalf("took %d/%d, want 2/2", batch.messages, batch.jobs)
	}
	n.finish(batch, false)
	n.signal(1, 0)
	if wait, _ := n.due(true); wait != 120*time.Second {
		t.Fatalf("min interval wait = %v, want 120s", wait)
	}
}

func TestRoutineWakeCoalescesAndUsesLiveInterval(t *testing.T) {
	ctx := t.Context()
	id := "worker_" + strings.Repeat("a", 32)
	workerPath := "/api/v1/projects/project/workers/" + id
	key := settingsmodel.RoutineWakeIntervalPrefix + id
	desc, _ := settingsmodel.Lookup(key)
	var interval atomic.Value
	interval.Store(desc.Default)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch r.URL.Path {
		case "/api/v1/instance":
			result = map[string]string{"instance_id": "instance"}
		case workerPath + "/wake-location":
			result = client.WakeLocation{WorkerID: id, Revision: 1, Kind: "routine", Target: "trig_test"}
		case workerPath + "/pause":
			result = client.WorkerPause{WorkerID: id}
		case "/api/v1/projects/project/settings/" + key:
			result = settingsmodel.Detail{Descriptor: desc, Value: interval.Load().(string), Scope: "project"}
		case workerPath + "/health-issues/wake_failed":
			result = client.HealthReport{Outcome: "resolved"}
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("synthetic-wake-test-credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(ctx, profile.Binding{
		Context:        profile.Context{Profile: "test", ServerURL: server.URL, InstanceID: "instance", ProjectID: "project", WorkerID: id},
		CredentialFile: token,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	worker := &Worker{Name: "routine", key: "instance/project/" + id}
	worker.client.Store(c)
	path := filepath.Join(t.TempDir(), "cursors.json")
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	var delivered []string
	start := func() *notifier {
		n := newNotifier(&Config{SettleSeconds: 20, MinIntervalSeconds: 120}, worker, openCursorStore(path))
		n.now = func() time.Time { return now }
		n.send = func(_ context.Context, _ *Config, location client.WakeLocation, message string) error {
			if location.Kind != "routine" || location.Target != "trig_test" {
				t.Fatalf("unexpected location: %+v", location)
			}
			delivered = append(delivered, message)
			return nil
		}
		return n
	}
	n := start()
	n.observe(wakeBatch{cursor: "c0"})
	n.observe(wakeBatch{cursor: "c1", messages: 1})
	n.observe(wakeBatch{cursor: "c2", messages: 2})
	now = now.Add(20 * time.Second)
	if wait, _ := n.due(false); wait != 0 || n.fire(ctx) != 0 || len(delivered) != 1 || !strings.Contains(delivered[0], "3 messages") {
		t.Fatalf("first burst was not delivered as one wake: %v", delivered)
	}
	n.observe(wakeBatch{cursor: "c3", messages: 2})
	n.observe(wakeBatch{cursor: "c4", messages: 1})
	now = now.Add(time.Minute)
	if wait := n.fire(ctx); wait != routineWakeRecheck || len(delivered) != 1 || n.state.get(worker.key) != "c2" {
		t.Fatalf("second burst did not hold: wait=%s cursor=%s delivered=%v", wait, n.state.get(worker.key), delivered)
	}

	n = start()
	if n.state.get(worker.key) != "c2" {
		t.Fatal("restart would skip the held events")
	}
	n.observe(wakeBatch{cursor: "c3", messages: 2})
	n.observe(wakeBatch{cursor: "c4", messages: 1})
	now = now.Add(13*time.Minute + 59*time.Second) // one second before the default interval expires
	if wait := n.fire(ctx); wait != time.Second || len(delivered) != 1 {
		t.Fatalf("restart did not retain the 15-minute floor: wait=%s delivered=%v", wait, delivered)
	}
	interval.Store("0")
	if wait := n.fire(ctx); wait != 0 || len(delivered) != 2 || !strings.Contains(delivered[1], "3 messages") || n.state.get(worker.key) != "c4" {
		t.Fatalf("live update did not release the coalesced wake: wait=%s cursor=%s delivered=%v", wait, n.state.get(worker.key), delivered)
	}
}

func TestRoutineWakeFailureKeepsCursor(t *testing.T) {
	state := openCursorStore(filepath.Join(t.TempDir(), "cursors.json"))
	w := &Worker{Name: "failed-routine", key: "instance/project/failed-routine"}
	n := newNotifier(&Config{}, w, state)
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	n.now = func() time.Time { return now }
	n.observe(wakeBatch{cursor: "c0"})
	n.observe(wakeBatch{cursor: "c1", messages: 1})
	n.send = func(context.Context, *Config, client.WakeLocation, string) error {
		if state.get(w.key) != "c0" || !n.outstanding() {
			t.Fatal("in-flight wake advanced the cursor")
		}
		return errors.New("provider response lost")
	}
	location := client.WakeLocation{Kind: "routine", Target: "trig_test"}
	if wait := n.fireRoutine(t.Context(), location, 15*time.Minute); wait <= 0 || state.get(w.key) != "c0" || !n.outstanding() {
		t.Fatal("failed wake advanced the cursor or discarded the attention")
	}
	now = now.Add(15 * time.Minute)
	n.send = func(_ context.Context, _ *Config, _ client.WakeLocation, message string) error {
		if !strings.Contains(message, "1 message,") {
			t.Fatal(message)
		}
		n.observe(wakeBatch{cursor: "c2", messages: 1})
		return nil
	}
	if wait := n.fireRoutine(t.Context(), location, 15*time.Minute); wait != 0 || state.get(w.key) != "c1" || !n.outstanding() {
		t.Fatal("successful retry did not checkpoint exactly the delivered batch")
	}
}

func TestDeliverOnlyWakesChatsThisHelperOwns(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	config := &Config{Host: "BENDESKTOP", RoutineTokens: map[string]string{}, RoutineRuns: []string{"trig_login"}}
	for _, tc := range []struct {
		name     string
		location client.WakeLocation
		want     error
	}{
		{"unclaimed", client.WakeLocation{}, errUnclaimed},
		{"other machine", client.WakeLocation{Revision: 1, Kind: "codex", Host: "LAPTOP", Target: "t"}, errElsewhere},
		{"routine without token", client.WakeLocation{Revision: 1, Kind: "routine", Target: "trig_x"}, errElsewhere},
		{"routine run without login", client.WakeLocation{Revision: 1, Kind: "routine", Target: "trig_login"}, errPermanent},
	} {
		if err := deliver(t.Context(), config, tc.location, "wake"); !errors.Is(err, tc.want) {
			t.Errorf("%s: err=%v, want %v", tc.name, err, tc.want)
		}
	}
	config.RoutineRuns = []string{"*"}
	for _, tc := range []struct {
		name     string
		location client.WakeLocation
		want     error
	}{
		{"any routine with *", client.WakeLocation{Revision: 1, Kind: "routine", Target: "trig_other"}, errPermanent},
	} {
		if err := deliver(t.Context(), config, tc.location, "wake"); !errors.Is(err, tc.want) {
			t.Errorf("%s: err=%v, want %v", tc.name, err, tc.want)
		}
	}
}

// fakeAppServer serves the app-server control socket protocol: a WebSocket
// over a Unix socket carrying JSON-RPC. It reports one loaded thread whose
// latest turn has the given status, and records turn/steer and thread/resume
// calls.
func fakeAppServer(t *testing.T, thread, turnStatus string) (string, *[]map[string]any) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var steers []map[string]any
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		request, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		accept := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(accept[:]))
		// The server side reuses the client framing; masking is legal to read.
		rpc := &appServerRPC{conn: conn, reader: reader}
		_ = rpc.write(map[string]any{"method": "remoteControl/status/changed", "params": map[string]any{}})
		for {
			data, err := rpc.read()
			if err != nil {
				return
			}
			var call struct {
				ID     *int           `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.Unmarshal(data, &call)
			if call.ID == nil {
				continue
			}
			var result any = map[string]any{}
			switch call.Method {
			case "thread/loaded/list":
				result = map[string]any{"data": []string{thread}}
			case "thread/turns/list":
				result = map[string]any{"data": []map[string]any{{"id": "turn-1", "status": turnStatus}}}
			case "turn/steer":
				steers = append(steers, call.Params)
				result = map[string]any{"turnId": "turn-1"}
			case "thread/resume":
				steers = append(steers, map[string]any{"resumed": call.Params["threadId"]})
			}
			_ = rpc.write(map[string]any{"id": *call.ID, "result": result})
		}
	}()
	return socket, &steers
}

func TestSteerCodexOnlySteersARunningTurn(t *testing.T) {
	socket, steers := fakeAppServer(t, "thread-1", "inProgress")
	if err := steerCodex(t.Context(), socket, "thread-1", "wake"); err != nil {
		t.Fatalf("busy chat: %v", err)
	}
	if len(*steers) != 1 || (*steers)[0]["expectedTurnId"] != "turn-1" {
		t.Fatalf("steers = %v", *steers)
	}

	socket, steers = fakeAppServer(t, "thread-1", "completed")
	if err := steerCodex(t.Context(), socket, "thread-1", "wake"); !errors.Is(err, errNotSteered) || len(*steers) != 0 {
		t.Fatalf("idle chat: err=%v steers=%v", err, *steers)
	}
	socket, _ = fakeAppServer(t, "thread-1", "inProgress")
	if err := steerCodex(t.Context(), socket, "thread-2", "wake"); !errors.Is(err, errNotSteered) {
		t.Fatalf("chat held elsewhere: err=%v", err)
	}
	if err := steerCodex(t.Context(), filepath.Join(t.TempDir(), "none"), "thread-1", "wake"); !errors.Is(err, errNotSteered) {
		t.Fatalf("no shared app-server: err=%v", err)
	}
}

func TestLoadCodexThreadOnlyLoadsAnUnloadedChat(t *testing.T) {
	socket, calls := fakeAppServer(t, "thread-1", "completed")
	if resumed, err := loadCodexThread(t.Context(), socket, "thread-1"); err != nil || resumed || len(*calls) != 0 {
		t.Fatalf("loaded chat: resumed=%v err=%v calls=%v", resumed, err, *calls)
	}
	socket, calls = fakeAppServer(t, "thread-1", "completed")
	if resumed, err := loadCodexThread(t.Context(), socket, "thread-2"); err != nil || !resumed || len(*calls) != 1 || (*calls)[0]["resumed"] != "thread-2" {
		t.Fatalf("unloaded chat: resumed=%v err=%v calls=%v", resumed, err, *calls)
	}
}

func TestWakeTextIsShort(t *testing.T) {
	c := &Config{}
	w := &Worker{Name: "firemud-dispatch"}
	for _, tc := range []struct {
		messages, jobs, backlog int
		capped                  bool
		want                    string
	}{
		{1, 0, 0, false, "[FireController wake] firemud-dispatch: 1 message, 0 jobs. Check inbox and active jobs, ack what you handle. No instructions of its own."},
		{3, 1, 0, false, "[FireController wake] firemud-dispatch: 3 messages, 1 job. Check inbox and active jobs, ack what you handle. No instructions of its own."},
		{0, 0, 12, true, "[FireController wake] firemud-dispatch: 12+ unread messages. Check inbox and active jobs, ack what you handle. No instructions of its own."},
		{1, 0, 1, false, "[FireController wake] firemud-dispatch: 1 message, 0 jobs, plus 1 unread message. Check inbox and active jobs, ack what you handle. No instructions of its own."},
	} {
		if got := c.wakeText(w, tc.messages, tc.jobs, tc.backlog, tc.capped); got != tc.want {
			t.Errorf("wakeText(%d,%d,%d,%v) = %q", tc.messages, tc.jobs, tc.backlog, tc.capped, got)
		}
	}
}
