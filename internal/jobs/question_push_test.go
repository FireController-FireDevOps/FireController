package jobs_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// phone plays both the browser that subscribes and Apple's push service.
type phone struct {
	t        *testing.T
	key      *ecdh.PrivateKey
	auth     []byte
	status   int
	requests []*http.Request
	messages []map[string]any
}

func (p *phone) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	p.requests = append(p.requests, r)
	p.messages = append(p.messages, p.open(body))
	return &http.Response{StatusCode: p.status, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
}

// open decrypts a message the way a browser does.
func (p *phone) open(body []byte) map[string]any {
	p.t.Helper()
	salt, public, sealed := body[:16], body[21:86], body[86:]
	sender, err := ecdh.P256().NewPublicKey(public)
	if err != nil {
		p.t.Fatal(err)
	}
	shared, _ := p.key.ECDH(sender)
	input, _ := hkdf.Key(sha256.New, shared, p.auth, "WebPush: info\x00"+string(p.key.PublicKey().Bytes())+string(public), 32)
	key, _ := hkdf.Key(sha256.New, input, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, input, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	plain, err := aead.Open(nil, nonce, sealed, nil)
	if err != nil || plain[len(plain)-1] != 2 {
		p.t.Fatalf("message does not open: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(plain[:len(plain)-1], &out); err != nil {
		p.t.Fatal(err)
	}
	return out
}

func (p *phone) subscription(silent bool) map[string]any {
	encode := base64.RawURLEncoding.EncodeToString
	return map[string]any{"endpoint": "https://web.push.apple.com/one", "p256dh": encode(p.key.PublicKey().Bytes()), "auth": encode(p.auth), "silent": silent}
}

func TestNewQuestionNotifiesTheUsersPhoneOnce(t *testing.T) {
	f := newQuestionFixture(t)
	user := f.login(f.admin, f.project)
	base := "/api/v1/projects/" + f.project
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	apple := &phone{t: t, key: key, auth: []byte("sixteen-byte-key"), status: 201}
	var reported []error
	pusher := jobs.NewQuestionPusher(f.store, &http.Client{Transport: apple}, func(err error) { reported = append(reported, err) })
	send := func(messages int) time.Time {
		t.Helper()
		next, err := pusher.SendDue(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(apple.messages) != messages {
			t.Fatalf("sent %d messages, want %d", len(apple.messages), messages)
		}
		return next
	}

	f.want(f.browse(user, "POST", base+"/question-devices", apple.subscription(false)), 409, "no_login_user")
	f.want(f.browse(user, "POST", base+"/question-user", map[string]any{"name": "Sam"}), 200, "")
	elsewhere := apple.subscription(false)
	elsewhere["endpoint"] = "https://example.org/push"
	f.want(f.browse(user, "POST", base+"/question-devices", elsewhere), 400, "unsupported_device")
	f.want(f.call("POST", base+"/question-devices", f.admin, "bearer", apple.subscription(false)), 403, "browser_session_required")
	f.want(f.browse(user, "POST", base+"/question-devices", apple.subscription(false)), 200, "")

	job := f.job(f.builder, "active")
	first := f.ask(job, map[string]any{"question": "Which look?", "whole_job": true})
	if next := send(1); !next.IsZero() {
		t.Fatalf("nothing should be left to send, next %v", next)
	}
	send(1)
	message := apple.messages[0]
	notification := message["notification"].(map[string]any)
	if message["web_push"] != float64(8030) || message["app_badge"] != "1" || notification["app_badge"] != "1" || notification["silent"] != false ||
		notification["body"] != "Which look?" || !strings.HasPrefix(notification["title"].(string), "builder asks") ||
		!strings.HasPrefix(notification["navigate"].(string), "http://localhost/projects/") || !strings.HasSuffix(notification["navigate"].(string), "/inbox") {
		t.Fatalf("message: %v", message)
	}
	checkPushSignature(t, apple.requests[0])

	// A silent phone still gets the number. Answering sends nothing.
	f.want(f.browse(user, "POST", base+"/question-devices", apple.subscription(true)), 200, "")
	second := f.ask(job, map[string]any{"question": "What name?", "held_step": "Rename it"})
	send(2)
	if last := apple.messages[1]; last["app_badge"] != "2" || last["notification"].(map[string]any)["silent"] != true {
		t.Fatalf("silent message: %v", last)
	}
	f.want(f.answer(user, first, 1, "reply", "The plain one"), 200, "")
	f.want(f.answer(user, second, 1, "reply", "Home"), 200, "")
	send(2)

	// A question that is settled before its notification leaves is not news.
	early := f.ask(job, map[string]any{"question": "Never mind?", "held_step": "Something"})
	f.want(f.agent("PATCH", "/jobs/"+job+"/questions/"+early, f.builder, map[string]any{"expected_revision": 1, "action": "withdraw", "text": "Found it"}), 200, "")
	send(2)

	// A push service that is down is tried again; a refusal is reported.
	apple.status = 503
	f.ask(job, map[string]any{"question": "Later?", "held_step": "Later"})
	if next := send(3); next.Before(time.Now().Add(30 * time.Second)) {
		t.Fatalf("retried too soon: %v", next)
	}
	due := func() {
		t.Helper()
		if _, err := f.store.DB().Exec(`UPDATE question_pushes SET due_at=0`); err != nil {
			t.Fatal(err)
		}
	}
	due()
	apple.status = 403
	send(4)
	var devices struct {
		Key     string
		Devices []struct {
			ID       string
			Silent   bool
			FailedAt string `json:"failed_at"`
		}
	}
	list := func() {
		t.Helper()
		devices.Devices = nil
		decodeResponse(t, f.want(f.browse(user, "GET", base+"/question-devices", nil), 200, ""), &devices)
	}
	if list(); len(reported) != 1 || len(devices.Devices) != 1 || devices.Devices[0].FailedAt == "" || !devices.Devices[0].Silent {
		t.Fatalf("after a refusal: %+v, reported %v", devices, reported)
	}

	// The login that added the phone has to keep its access.
	apple.status = 201
	const other = "synthetic-question-second-login-token"
	f.grant(f.project, other, "read", "write", "manage")
	again := f.login(other, f.project)
	f.want(f.browse(again, "POST", base+"/question-user", map[string]any{"same_person": true}), 200, "")
	if _, err := f.store.DB().Exec(`UPDATE credentials SET revoked=1 WHERE principal_id IN (SELECT principal_id FROM user_devices)`); err != nil {
		t.Fatal(err)
	}
	f.ask(job, map[string]any{"question": "Still there?", "held_step": "Check"})
	send(4)
	decodeResponse(t, f.want(f.browse(again, "GET", base+"/question-devices", nil), 200, ""), &devices)
	if len(devices.Devices) != 0 {
		t.Fatalf("a revoked login's phone still shows as on: %+v", devices)
	}
	if _, err := f.store.DB().Exec(`UPDATE credentials SET revoked=0`); err != nil {
		t.Fatal(err)
	}

	// A phone that turned notifications off is forgotten.
	apple.status = 410
	f.ask(f.job(f.builder, "active"), map[string]any{"question": "Gone?", "held_step": "Go"})
	send(5)
	if list(); len(devices.Devices) != 0 {
		t.Fatalf("after the phone unsubscribed: %+v", devices)
	}
	f.want(f.browse(user, "POST", base+"/question-devices", apple.subscription(false)), 200, "")
	list()
	f.want(f.browse(user, "POST", base+"/question-devices/"+devices.Devices[0].ID+"/remove", map[string]any{}), 200, "")
	if list(); len(devices.Devices) != 0 {
		t.Fatalf("after removing the phone: %+v", devices)
	}
}

func TestQuietTimeHoldsQuestionNotifications(t *testing.T) {
	f := newQuestionFixture(t)
	if err := opvars.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	user := f.login(f.admin, f.project)
	base := "/api/v1/projects/" + f.project
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	apple := &phone{t: t, key: key, auth: []byte("sixteen-byte-key"), status: 201}
	f.want(f.browse(user, "POST", base+"/question-user", map[string]any{"name": "Sam"}), 200, "")
	f.want(f.browse(user, "POST", base+"/question-devices", apple.subscription(false)), 200, "")
	setting, _ := settingsmodel.Lookup(settingsmodel.QuietUntil)
	revision := 0
	quiet := func(end time.Time) {
		t.Helper()
		revision++
		if _, err := f.store.DB().Exec(`INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES('',?,?,?,'person','2026-12-22T00:00:00Z')`,
			setting.StorageKey(), revision, end.UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	send := func(messages int) time.Time {
		t.Helper()
		// A new pusher each time, as after a restart.
		next, err := jobs.NewQuestionPusher(f.store, &http.Client{Transport: apple}, func(err error) { t.Error(err) }).SendDue(t.Context())
		if err != nil || len(apple.messages) != messages {
			t.Fatalf("sent %d messages, want %d; error %v", len(apple.messages), messages, err)
		}
		return next
	}
	quiet(time.Now().Add(8 * time.Hour))
	job := f.job(f.builder, "active")
	settled := f.ask(job, map[string]any{"question": "Which look?", "held_step": "Paint"})
	f.ask(job, map[string]any{"question": "What name?", "held_step": "Rename"})
	if next := send(0); next.IsZero() || next.After(time.Now().Add(2*time.Minute)) {
		t.Fatalf("would not notice an early end: next look %v", next)
	}
	// Hours later one is still open. Its hour to be sent starts when quiet ends.
	if _, err := f.store.DB().Exec(`UPDATE question_pushes SET created_at=created_at-28800`); err != nil {
		t.Fatal(err)
	}
	f.want(f.answer(user, settled, 1, "reply", "The plain one"), 200, "")
	quiet(time.Now().Add(-time.Minute))
	if next := send(1); !next.IsZero() || apple.messages[0]["notification"].(map[string]any)["body"] != "What name?" {
		t.Fatalf("after quiet time: next %v, sent %v", next, apple.messages)
	}
	send(1)
}

// checkPushSignature verifies the request the way a push service does.
func checkPushSignature(t *testing.T, r *http.Request) {
	t.Helper()
	token, public, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 || r.Header.Get("TTL") == "" || r.Header.Get("Content-Encoding") != "aes128gcm" {
		t.Fatalf("headers: %v", r.Header)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(public)
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		t.Fatal(err)
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(signature) != 64 || !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Fatal("the request is not signed by the key it names")
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Aud != "https://web.push.apple.com" || claims.Sub != "http://localhost" || claims.Exp > time.Now().Add(24*time.Hour).Unix() {
		t.Fatalf("claims %s: %v", payload, err)
	}
}
