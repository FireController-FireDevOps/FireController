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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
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
	n.lastWake = now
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
			result = client.WakeLocation{WorkerID: id, Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_test"}}
		case "/api/v1/projects/project/inbox/" + id + "/wake-digest":
			result = client.WakeInboxDigest{Pending: 3, Oldest: &client.WakeDigestEntry{CreatedAt: "2026-12-12T08:00:00Z", Sender: "CI Scout", Preview: "Ready"}}
		case workerPath + "/pause":
			result = client.WorkerPause{WorkerID: id}
		case "/api/v1/projects/project/settings/" + key:
			result = settingsmodel.Detail{Descriptor: desc, Value: interval.Load().(string), Scope: "project"}
		case "/api/v1/projects/project":
			result = map[string]any{"id": "project", "handle": "project", "name": "project", "github_repository_id": 1, "repository": "example/project"}
		case workerPath + "/health-issues/wake_failed":
			result = client.HealthReport{Outcome: "unchanged"}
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
	if wait, _ := n.due(false); wait != 0 || n.fire(ctx) != 0 || len(delivered) != 1 || !strings.Contains(delivered[0], "3 pending") {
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
	if wait := n.fire(ctx); wait != 0 || len(delivered) != 2 || !strings.Contains(delivered[1], "3 pending") || n.state.get(worker.key) != "c4" {
		t.Fatalf("live update did not release the coalesced wake: wait=%s cursor=%s delivered=%v", wait, n.state.get(worker.key), delivered)
	}
}

func TestRoutineWakeFailureKeepsCursor(t *testing.T) {
	state := openCursorStore(filepath.Join(t.TempDir(), "cursors.json"))
	w := &Worker{Name: "failed-routine", key: "instance/project/failed-routine"}
	n := newNotifier(&Config{}, w, state)
	now := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	n.now = func() time.Time { return now }
	n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) {
		return client.WakeInboxDigest{Pending: 1, Oldest: &client.WakeDigestEntry{CreatedAt: now.Format(time.RFC3339Nano), Sender: "CI Scout"}}, nil
	}
	n.observe(wakeBatch{cursor: "c0"})
	n.observe(wakeBatch{cursor: "c1", messages: 1})
	n.send = func(context.Context, *Config, client.WakeLocation, string) error {
		if state.get(w.key) != "c0" || !n.outstanding() {
			t.Fatal("in-flight wake advanced the cursor")
		}
		return errors.New("provider response lost")
	}
	location := client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_test"}}
	if wait := n.fireRoutine(t.Context(), location, 15*time.Minute); wait <= 0 || state.get(w.key) != "c0" || !n.outstanding() {
		t.Fatal("failed wake advanced the cursor or discarded the attention")
	}
	now = now.Add(15 * time.Minute)
	n.send = func(_ context.Context, _ *Config, _ client.WakeLocation, message string) error {
		if !strings.Contains(message, "1 pending,") {
			t.Fatal(message)
		}
		n.observe(wakeBatch{cursor: "c2", messages: 1})
		return nil
	}
	if wait := n.fireRoutine(t.Context(), location, 15*time.Minute); wait != 0 || state.get(w.key) != "c1" || !n.outstanding() {
		t.Fatal("successful retry did not checkpoint exactly the delivered batch")
	}
	now = now.Add(15 * time.Minute)
	n.send = func(context.Context, *Config, client.WakeLocation, string) error { return errPermanent }
	if wait := n.fireRoutine(t.Context(), location, 15*time.Minute); wait != routineWakeRecheck || state.get(w.key) != "c1" || !n.outstanding() {
		t.Fatal("configuration failure discarded routine events")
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
		{"other machine", client.WakeLocation{Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Host: "LAPTOP", Target: "t"}}, errElsewhere},
		{"routine without token", client.WakeLocation{Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_x"}}, errElsewhere},
		{"routine run without login", client.WakeLocation{Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_login"}}, errPermanent},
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
		{"any routine with *", client.WakeLocation{Revision: 1, WakeLocationClaim: client.WakeLocationClaim{Kind: "routine", Target: "trig_other"}}, errPermanent},
	} {
		if err := deliver(t.Context(), config, tc.location, "wake"); !errors.Is(err, tc.want) {
			t.Errorf("%s: err=%v, want %v", tc.name, err, tc.want)
		}
	}
}

func shortWakeSocketTempDir(t *testing.T) string {
	t.Helper()
	// Use the short system path, not t.TempDir's test-name component or
	// a potentially deep TMPDIR. MkdirTemp creates a private directory.
	if runtime.GOOS == "windows" {
		return t.TempDir()
	}
	dir, err := os.MkdirTemp("/tmp", "fcw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

// fakeAppServer serves the app-server control socket protocol: a WebSocket
// over a Unix socket carrying JSON-RPC. It reports one loaded thread whose
// latest turn has the given status, and records turn/steer and thread/resume
// calls.
func fakeAppServer(t *testing.T, thread, turnStatus string) (string, func() []map[string]any) {
	t.Helper()
	socket := filepath.Join(shortWakeSocketTempDir(t), "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var mu sync.Mutex
	var steers []map[string]any
	record := func(call map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		steers = append(steers, call)
	}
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
				if turnStatus == "disconnect" {
					result = map[string]any{"data": []map[string]any{{"id": "turn-1", "status": "inProgress"}}}
					break
				}
				result = map[string]any{"data": []map[string]any{{"id": "turn-1", "status": turnStatus}}}
			case "turn/steer":
				if turnStatus == "disconnect" {
					return
				}
				record(call.Params)
				result = map[string]any{"turnId": "turn-1"}
			case "thread/resume":
				record(map[string]any{"resumed": call.Params["threadId"]})
			}
			_ = rpc.write(map[string]any{"id": *call.ID, "result": result})
		}
	}()
	return socket, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), steers...)
	}
}

func TestCheckPeerRefusesAnotherUsersSocket(t *testing.T) {
	socket, _ := fakeAppServer(t, "thread-1", "inProgress")
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := checkPeer(conn, os.Getuid()); err != nil {
		t.Fatal("own socket refused:", err)
	}
	if checkPeer(conn, os.Getuid()+1) == nil {
		t.Fatal("another user's socket accepted")
	}
}

func TestUnknownSteerDoesNotFallBackToQueue(t *testing.T) {
	socket, _ := fakeAppServer(t, "thread-1", "disconnect")
	err := steerCodex(t.Context(), socket, "thread-1", "synthetic wake")
	if !errors.Is(err, errSteerUnknown) || errors.Is(err, errNotSteered) {
		t.Fatal(err)
	}
}

func TestSteerCodexOnlySteersARunningTurn(t *testing.T) {
	deep := filepath.Join(t.TempDir(), strings.Repeat("d", 110))
	if err := os.Mkdir(deep, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", deep)
	socket, steers := fakeAppServer(t, "thread-1", "inProgress")
	if err := steerCodex(t.Context(), socket, "thread-1", "wake"); err != nil {
		t.Fatalf("busy chat: %v", err)
	}
	if len(steers()) != 1 || steers()[0]["expectedTurnId"] != "turn-1" {
		t.Fatalf("steers = %v", steers())
	}

	socket, steers = fakeAppServer(t, "thread-1", "completed")
	if err := steerCodex(t.Context(), socket, "thread-1", "wake"); !errors.Is(err, errNotSteered) || len(steers()) != 0 {
		t.Fatalf("idle chat: err=%v steers=%v", err, steers())
	}
	socket, _ = fakeAppServer(t, "thread-1", "inProgress")
	if err := steerCodex(t.Context(), socket, "thread-2", "wake"); !errors.Is(err, errNotSteered) {
		t.Fatalf("chat held elsewhere: err=%v", err)
	}
	if err := steerCodex(t.Context(), filepath.Join(shortWakeSocketTempDir(t), "none"), "thread-1", "wake"); !errors.Is(err, errNotSteered) {
		t.Fatalf("no shared app-server: err=%v", err)
	}
}

func TestLoadCodexThreadOnlyLoadsAnUnloadedChat(t *testing.T) {
	socket, calls := fakeAppServer(t, "thread-1", "completed")
	if resumed, err := loadCodexThread(t.Context(), socket, "thread-1"); err != nil || resumed || len(calls()) != 0 {
		t.Fatalf("loaded chat: resumed=%v err=%v calls=%v", resumed, err, calls())
	}
	socket, calls = fakeAppServer(t, "thread-1", "completed")
	if resumed, err := loadCodexThread(t.Context(), socket, "thread-2"); err != nil || !resumed || len(calls()) != 1 || calls()[0]["resumed"] != "thread-2" {
		t.Fatalf("unloaded chat: resumed=%v err=%v calls=%v", resumed, err, calls())
	}
}

func TestWakeTextIsShort(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	worker := &Worker{Name: "Dispatch"}
	digest := client.WakeInboxDigest{
		Pending: 5, OverHour: 2,
		Oldest:   &client.WakeDigestEntry{CreatedAt: now.Add(-14 * time.Hour).Format(time.RFC3339Nano), Sender: "CI Scout", Preview: "#3554 ready to queue"},
		Repeated: []client.WakeDigestEntry{{Sender: "Controller", Preview: "Job blocked", Notices: 3}},
	}
	const summary = "5 pending, 2 over 1h, oldest 14h from CI Scout: \"#3554 ready to queue\"\nController (3 notices): \"Job blocked\""
	want := "[FireController wake] Dispatch. Check your inbox, ack what you handle.\n" + summary
	if got := wakeText(worker, digest, 0, now); got != want {
		t.Fatalf("inbox wake text = %q, want %q", got, want)
	}
	want = "[FireController wake] Dispatch. Check inbox and active jobs, ack what you handle.\n1 ready job\n" + summary
	if got := wakeText(worker, digest, 1, now); got != want {
		t.Fatalf("wake text = %q, want %q", got, want)
	}
}

func TestInboxReminderCoalescesAndStopsOnAcknowledgment(t *testing.T) {
	created := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	now := created
	worker := &Worker{Name: "Dispatch", key: "instance/project/dispatch"}
	path := filepath.Join(t.TempDir(), "cursors.json")
	digest := client.WakeInboxDigest{Pending: 1, Oldest: &client.WakeDigestEntry{CreatedAt: created.Format(time.RFC3339Nano), Sender: "CI Scout", Preview: "Old message"}}
	sends := 0
	busy := false
	restart := func() *notifier {
		n := newNotifier(&Config{MinIntervalSeconds: 120}, worker, openCursorStore(path))
		n.now = func() time.Time { return now }
		n.hostLookup = func(context.Context) (client.WakeLocation, error) {
			return client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Target: "thread"}}, nil
		}
		n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) { return digest, nil }
		n.send = func(_ context.Context, _ *Config, _ client.WakeLocation, text string) error {
			if !strings.Contains(text, digest.Oldest.Preview) {
				t.Fatalf("stale digest: %s", text)
			}
			if busy {
				return errBusy
			}
			sends++
			return nil
		}
		return n
	}
	n := restart()
	now = created.Add(time.Hour - time.Second)
	n.scheduleReminder(created, 0, 0)
	if n.outstanding() {
		t.Fatal("reminder queued before one hour")
	}
	n.signal(1, 0)
	if wait := n.fire(t.Context()); wait != 0 || sends != 1 {
		t.Fatalf("initial arrival: wait=%v sends=%d", wait, sends)
	}
	now = created.Add(time.Hour)
	n.scheduleReminder(created, 0, 0)
	n.scheduleReminder(created, 0, 0)
	n.signal(2, 0)
	if !n.pending.reminder || n.pending.messages != 2 || len(n.kick) != 1 {
		t.Fatalf("reminder did not join single batch: %+v", n.pending)
	}
	if wait, pending := n.due(true); !pending || wait != 119*time.Second {
		t.Fatalf("reminder bypassed local interval: pending=%v wait=%v", pending, wait)
	}
	now = now.Add(119 * time.Second)
	busy = true
	if wait := n.fire(t.Context()); wait != 2*time.Minute || !n.outstanding() || sends != 1 {
		t.Fatalf("wake was lost or duplicated while earlier wake was queued: wait=%v sends=%d", wait, sends)
	}
	now = now.Add(2 * time.Minute)
	busy = false
	digest.Oldest.Preview = "Current preview"
	if wait := n.fire(t.Context()); wait != 0 || n.outstanding() || sends != 2 {
		t.Fatalf("coalesced reminder delivery: wait=%v sends=%d", wait, sends)
	}
	n = restart()
	now = now.Add(4*time.Hour - time.Second)
	n.scheduleReminder(created, 0, 0)
	if n.outstanding() {
		t.Fatal("restart forgot the four-hour cadence")
	}
	now = now.Add(time.Second)
	n.scheduleReminder(created, 0, 0)
	if !n.outstanding() {
		t.Fatal("no reminder after four hours")
	}
	digest = client.WakeInboxDigest{}
	if wait := n.fire(t.Context()); wait != 0 || n.outstanding() || sends != 2 {
		t.Fatalf("acknowledgment did not cancel reminder: wait=%v sends=%d", wait, sends)
	}
}

func TestLocalWakeWaitsForPauseState(t *testing.T) {
	id := "worker_" + strings.Repeat("b", 32)
	workerPath := "/api/v1/projects/project/workers/" + id
	var checks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/instance":
			_ = json.NewEncoder(w).Encode(map[string]string{"instance_id": "instance"})
		case workerPath + "/pause":
			if checks.Add(1) == 1 {
				http.Error(w, "temporarily unavailable", http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(client.WorkerPause{WorkerID: id, Paused: true, Revision: 1})
		default:
			t.Errorf("continued delivery without a confirmed unpaused worker: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("synthetic-wake-test-credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(t.Context(), profile.Binding{
		Context:        profile.Context{Profile: "test", ServerURL: server.URL, InstanceID: "instance", ProjectID: "project", WorkerID: id},
		CredentialFile: token,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	worker := &Worker{Name: "local", key: "instance/project/" + id}
	worker.client.Store(c)
	n := newNotifier(&Config{}, worker, nil)
	n.signal(1, 0)
	if n.fire(t.Context()) <= 0 || !n.outstanding() {
		t.Fatal("unreadable pause lost the pending wake")
	}
	if n.fire(t.Context()) != 0 || n.outstanding() {
		t.Fatal("confirmed pause did not suppress the wake")
	}
}

func TestQuietHoursUseWallClockAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Time{time.Date(2026, 3, 8, 0, 0, 0, 0, loc), time.Date(2026, 11, 1, 0, 0, 0, 0, loc)} {
		for _, start := range []string{"00:00", "23:00"} {
			c := Config{QuietHours: &QuietHours{Start: start, End: "08:00"}}
			want := time.Date(d.Year(), d.Month(), d.Day(), 8, 0, 0, 0, loc)
			at := d
			if start == "23:00" {
				at = d.Add(-time.Minute)
			}
			if got := c.quietUntil(at); !got.Equal(want) || !c.quietUntil(want).IsZero() {
				t.Fatalf("%v: %v, want %v", at, got, want)
			}
		}
	}
}

func TestUncertainOpenRequiresFreshResolution(t *testing.T) {
	r := &fakeReporter{}
	w := &Worker{id: "worker_test", manager: r}
	p := newProblems()
	p.resolve(w, "wake_stuck")
	r.down = true
	p.raise(w, "wake_stuck", "test")
	r.down = false
	p.resolve(w, "wake_stuck")
	if len(r.health) != 2 {
		t.Fatal(r.health)
	}
}

func TestQueueInspectionDistinguishesMissingAndUnreadable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	if pending, err := codexWakeWaiting(t.Context(), "test"); err != nil || pending {
		t.Fatal(pending, err)
	}
	if err := os.WriteFile(filepath.Join(home, "queue_1.sqlite"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := codexWakeWaiting(t.Context(), "test"); err == nil {
		t.Fatal("unreadable queue accepted")
	}
}
func TestClaudeRejectAfterAuthAck(t *testing.T) {
	if !permanent(checkClaudeReplies(strings.NewReader("{\"type\":\"auth_ok\"}\n{\"type\":\"error\"}\n"), 12)) {
		t.Fatal("missed user rejection")
	}
	if err := checkClaudeReplies(strings.NewReader(""), 12); err != nil {
		t.Fatal(err)
	}
}

func TestRoutineNeedsDurableCheckpoint(t *testing.T) {
	state := openCursorStore(filepath.Join(t.TempDir(), "state"))
	n := newNotifier(&Config{}, &Worker{key: "checkpoint"}, state)
	n.inboxLookup = func(context.Context) (client.WakeInboxDigest, error) { return client.WakeInboxDigest{}, nil }
	n.observe(wakeBatch{cursor: "c1", jobs: 1})
	state.loadErr = errors.New("state unreadable")
	n.send = func(context.Context, *Config, client.WakeLocation, string) error {
		t.Fatal("sent before saving")
		return nil
	}
	var location client.WakeLocation
	location.Kind = "routine"
	if n.fireRoutine(t.Context(), location, time.Minute) <= 0 || !n.outstanding() || !n.lastRoutineAttempt.IsZero() {
		t.Fatal("failed checkpoint lost work or started cooldown")
	}
	state.loadErr = nil
	sent := false
	n.send = func(context.Context, *Config, client.WakeLocation, string) error {
		sent = true
		if state.get(routineWakeKey(n.worker.key)) == "" {
			t.Fatal("missing checkpoint")
		}
		return nil
	}
	if n.fireRoutine(t.Context(), location, time.Minute) != 0 || !sent || n.outstanding() {
		t.Fatal("retry failed")
	}
}

func TestQueueLocksArePerChat(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	unlock, err := lockCodexQueue(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	other, err := lockCodexQueue(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	other()
	wait, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if release, err := lockCodexQueue(wait, "first"); err == nil {
		release()
		t.Fatal("same chat overlapped")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestLiveClaudeWithoutKeyWaits(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	dir := claudeSessionsDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(claudeRegistration{PID: os.Getpid(), SessionID: "live", MessagingSocketPath: "unused"})
	if err := os.WriteFile(filepath.Join(dir, "one.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := deliverClaude(t.Context(), "live", "wake"); err == nil || permanent(err) || errors.Is(err, errNoChat) {
		t.Fatalf("expected transient failure: %v", err)
	}
}

func TestStuckWatchFollowsChat(t *testing.T) {
	n := newNotifier(&Config{StuckMinutes: 5}, &Worker{key: "stuck-watch"}, nil)
	n.watchCodex("one")
	first := n.stuckTimer
	n.watchCodex("one")
	if first != n.stuckTimer {
		t.Fatal("same chat restarted the timer")
	}
	n.watchCodex("two")
	defer n.stuckTimer.Stop()
	if n.stuckThread != "two" || n.stuckTimer == first || first.Stop() {
		t.Fatal("old watcher still running")
	}
}

func TestRoutineRequestTimeoutIsTransient(t *testing.T) {
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		if permanentStatus(status) {
			t.Errorf("status %d should retry", status)
		}
	}
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestHeaderFieldsTooLarge, http.StatusUnavailableForLegalReasons} {
		if !permanentStatus(status) {
			t.Errorf("status %d should stop", status)
		}
	}
}

func TestQuietUntilSkippedAndRepeatedEnd(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ now, end, want string }{
		{"2026-03-08T01:45:45-05:00", "02:30", "2026-03-08T03:00:00-04:00"},
		{"2026-11-01T01:15:10-04:00", "01:30", "2026-11-01T01:30:00-04:00"},
		{"2026-11-01T01:15:10-05:00", "01:30", "2026-11-01T01:30:00-05:00"},
	} {
		now, err := time.Parse(time.RFC3339, tc.now)
		if err != nil {
			t.Fatal(err)
		}
		c := Config{QuietHours: &QuietHours{Start: "22:00", End: tc.end}}
		if got := c.quietUntil(now.In(loc)); got.Format(time.RFC3339) != tc.want || !c.quietUntil(got).IsZero() {
			t.Errorf("from %s got %v, want %s", tc.now, got, tc.want)
		}
	}
}

func TestStuckWatchFollowsNewQueueEntry(t *testing.T) {
	n := newNotifier(&Config{StuckMinutes: 5}, &Worker{key: "new-queue-entry"}, nil)
	defer func() { n.stuckTimer.Stop() }()
	n.queuedAt = time.Unix(100, 0)
	n.watchCodex("one")
	first := n.stuckTimer
	n.queuedAt = time.Time{} // busy, no new entry
	n.watchCodex("one")
	if n.stuckTimer != first {
		t.Fatal("busy reset timer")
	}
	n.queuedAt = time.Unix(101, 0)
	n.watchCodex("one")
	if n.stuckTimer == first || first.Stop() {
		t.Fatal("new entry inherited old timer")
	}
}

func TestLiveCursorAdvancesWithUnreadableCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursors.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	store := openCursorStore(path)
	n := newNotifier(&Config{}, &Worker{key: "worker"}, store)
	for _, cursor := range []string{"first", "second"} {
		n.observe(wakeBatch{messages: 1, cursor: cursor})
		batch := n.take()
		if batch.cursor != cursor || batch.messages != 1 {
			t.Fatalf("replayed attention: %+v", batch)
		}
		n.finish(batch, false)
		if n.outstanding() || store.get("worker") != "" {
			t.Fatal("failed checkpoint changed live or saved attention")
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{" {
		t.Fatal("original checkpoint changed", err)
	}
}

func TestQuietHoursRecheckedAfterActivityWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := activity
		activity = newWakeActivity()
		defer func() { activity = previous }()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		target := "test"
		var calls atomic.Int32
		n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error { calls.Add(1); return nil })
		n.config.QuietHours = &QuietHours{Start: "22:00", End: "08:00"}
		n.now = func() time.Time { return time.Now().UTC() }
		time.Sleep(22*time.Hour - time.Second)
		if err := activity.Lock(ctx); err != nil {
			t.Fatal(err)
		}
		n.signal(1, 0)
		go n.run(ctx)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		activity.Unlock()
		synctest.Wait()
		if calls.Load() != 0 || !n.outstanding() {
			t.Fatal("wake escaped during quiet hours")
		}
		time.Sleep(10*time.Hour - time.Second)
		synctest.Wait()
		if calls.Load() != 1 || n.outstanding() {
			t.Fatal("wake did not resume after quiet hours")
		}
		cancel()
		synctest.Wait()
	})
}

func TestStuckWatchRetriesResolution(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		target := "drained"
		reporter := &fakeReporter{}
		n := hostNotifier(t, nil, reporter, &target, nil)
		defer n.stopWatches()
		n.config.StuckMinutes = 1
		openProblems.raise(n.worker, "wake_stuck", "test")
		reporter.down = true
		n.watchCodex(target)
		time.Sleep(time.Minute)
		synctest.Wait()
		n.mu.Lock()
		retry := n.stuckTimer != nil
		reporter.down = false
		n.mu.Unlock()
		if !retry {
			t.Fatal("lost retry after report failure")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.stuckTimer != nil || len(reporter.health) != 2 || !strings.HasSuffix(reporter.health[1], "wake_stuck resolved") {
			t.Fatal(reporter.health)
		}
	})
}

func TestCursorRetriesSyncAfterRename(t *testing.T) {
	dir := t.TempDir()
	state := openCursorStore(filepath.Join(dir, "state"))
	key := routineWakeKey("test")
	calls := 0
	failed := errors.New("sync failed")
	syncDir := func(path string) error {
		calls++
		if path != dir || openCursorStore(state.path).get(key) != "new" {
			t.Fatal("sync before rename or wrong directory")
		}
		if calls == 1 {
			return failed
		}
		return syncCursorDirectory(path)
	}
	if err := state.replaceWithSync(key, "new", syncDir); !errors.Is(err, failed) || state.get(key) != "new" {
		t.Fatal(err, state.get(key))
	}
	for range 2 {
		if err := state.replaceWithSync(key, "new", syncDir); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("directory synced %d times", calls)
	}
}

type cancellingFrames struct {
	net.Conn
	cancel        context.CancelFunc
	after, writes int
}

func (c *cancellingFrames) Write(p []byte) (int, error) {
	c.writes++
	if c.writes == c.after {
		c.cancel()
	}
	return len(p), nil
}

func TestClaudeFramesRespectCancellation(t *testing.T) {
	for _, after := range []int{0, 1, 2} {
		ctx, cancel := context.WithCancel(t.Context())
		left, right := net.Pipe()
		c := &cancellingFrames{Conn: left, cancel: cancel, after: after}
		if after == 0 {
			cancel()
		}
		err := writeClaudeFrames(ctx, c, "fixture", "example")
		cancel()
		left.Close()
		right.Close()
		if c.writes != after || (after == 2 && err != nil) || (after < 2 && !errors.Is(err, context.Canceled)) {
			t.Errorf("cancel after %d: writes %d, error %v", after, c.writes, err)
		}
	}
}

func TestClaudeCancelUnblocksWrite(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- writeClaudeFrames(ctx, left, "fixture", "example") }()
	if _, err := bufio.NewReader(right).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write still blocked")
	}
}

func TestFailedWakeResolutionWithoutAnotherWake(t *testing.T) {
	for _, newFailure := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			target := "chat"
			reporter := &fakeReporter{}
			n := hostNotifier(t, nil, reporter, &target, nil)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			openProblems.raise(n.worker, "wake_failed", "first")
			reporter.down = true
			n.reportDelivery(client.WakeLocation{}, wakeBatch{}, nil, false)
			reporter.down = false
			want := "wake_failed resolved"
			if newFailure {
				n.reportDelivery(client.WakeLocation{}, wakeBatch{}, errPermanent, false)
				want = "wake_failed open"
			}
			go n.run(ctx)
			time.Sleep(3 * time.Minute)
			synctest.Wait()
			if len(reporter.health) != 2 || !strings.HasSuffix(reporter.health[1], want) {
				t.Fatal(reporter.health)
			}
		})
	}
}

func TestClaudeReplyReadFailureRetainsWakeWithoutImmediateRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target, calls := "working", 0
		n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error {
			calls++
			return checkClaudeReplies(iotest.ErrReader(errors.New("reply interrupted")), 1)
		})
		n.signal(1, 1)
		wait := n.fire(t.Context())
		if calls != 1 || wait < routineWakeRecheck || n.pending.messages != 1 || n.pending.jobs != 1 {
			t.Fatalf("calls=%d wait=%v pending=%+v", calls, wait, n.pending)
		}
	})
}

type healthDetailRecorder struct {
	fakeReporter
	detail string
}

func (r *healthDetailRecorder) ReportHealthIssue(_ context.Context, _, _, _, _, detail, _ string) (client.HealthReport, error) {
	r.detail = detail
	return client.HealthReport{}, nil
}

func TestHealthDetailPreservesUTF8Limit(t *testing.T) {
	r := &healthDetailRecorder{}
	w := &Worker{manager: r}
	for _, suffix := range []string{"é", "話", "🌒"} {
		for room := 1; room <= len(suffix); room++ {
			prefix := strings.Repeat("a", 2000-room)
			want := prefix
			if room == len(suffix) {
				want += suffix
			}
			if !report(w, "wake_failed", "open", prefix+suffix+"!") || r.detail != want {
				t.Errorf("%d bytes left for %q, got %d bytes, want %d", room, suffix, len(r.detail), len(want))
			}
		}
	}
}

func TestQuietHoursAtWakeRetry(t *testing.T) {
	for _, before := range []time.Duration{time.Second, time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(22*time.Hour - before)
			target, calls := "working", 0
			n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error {
				calls++
				if calls == 1 {
					return errBeforeMessage
				}
				return nil
			})
			n.config.QuietHours = &QuietHours{Start: "22:00", End: "08:00"}
			n.now = func() time.Time { return time.Now().UTC() }
			n.signal(1, 1)
			wait := n.fire(t.Context())
			if before == time.Second {
				if calls != 1 || wait != 10*time.Hour-4*time.Second || n.pending.messages != 1 || n.pending.jobs != 1 {
					t.Fatalf("during quiet hours: calls=%d wait=%v pending=%+v", calls, wait, n.pending)
				}
				time.Sleep(wait)
				wait = n.fire(t.Context())
			}
			if calls != 2 || wait != 0 || n.outstanding() {
				t.Fatalf("outside quiet hours: calls=%d wait=%v outstanding=%t", calls, wait, n.outstanding())
			}
		})
	}
}

func TestQuietHoursBeforeFallbackAndRoutine(t *testing.T) {
	now := time.Date(2026, 12, 23, 21, 59, 59, 0, time.UTC)
	target, calls := "missing", 0
	store := openCursorStore(filepath.Join(t.TempDir(), "cursors.json"))
	n := hostNotifier(t, store, &fakeReporter{}, &target, func(string, string) error {
		calls++
		now = now.Add(time.Second)
		return errNoChat
	})
	n.now = func() time.Time { return now }
	n.config.QuietHours = &QuietHours{Start: "22:00", End: "08:00"}
	store.set(lastChatKey(n.worker.key), "codex previous")
	n.signal(1, 0)
	n.fire(t.Context())
	if calls != 1 || !n.outstanding() {
		t.Fatal("a fallback escaped quiet hours or lost the pending wake")
	}
	wait := n.fireRoutine(t.Context(), client.WakeLocation{}, 0)
	if calls != 1 || wait != 10*time.Hour || !n.outstanding() || !n.lastRoutineAttempt.IsZero() {
		t.Fatal("routine dispatch or cooldown started during quiet hours")
	}
}
