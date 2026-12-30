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
)

// phone plays both the browser that subscribes and Apple's push service.
type phone struct {
	t        *testing.T
	key      *ecdh.PrivateKey
	auth     []byte
	status   int
	requests []*http.Request
	messages []map[string]any
	// during runs once, while the next message is on its way.
	during func()
}

func (p *phone) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	status := p.status
	p.requests = append(p.requests, r)
	p.messages = append(p.messages, p.open(body))
	if during := p.during; during != nil {
		p.during = nil
		during()
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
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

	f.want(f.browse(user, "POST", base+"/my-profile", map[string]any{"name": "Sam"}), 200, "")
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
	if message["web_push"] != float64(8030) || message["app_badge"] != "1" || notification["app_badge"] != "1" || notification["silent"] != false || notification["tag"] != first ||
		notification["body"] != "Which look?" || !strings.HasPrefix(notification["title"].(string), "builder asks") ||
		!strings.HasPrefix(notification["navigate"].(string), "http://localhost/projects/") || !strings.Contains(notification["navigate"].(string), "/inbox#question_") {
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

// What happens while one notification is on its way counts for the ones after it.
func TestChangesDuringASendCount(t *testing.T) {
	f := newQuestionFixture(t)
	f.person(samLogin, "Sam")
	user := f.person(kimLogin, "Kim")
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	apple := &phone{t: t, key: key, auth: []byte("sixteen-byte-key"), status: 201}
	f.want(f.browse(user, "POST", "/api/v1/projects/"+f.project+"/question-devices", apple.subscription(false)), 200, "")
	pusher := jobs.NewQuestionPusher(f.store, &http.Client{Transport: apple}, func(err error) { t.Error(err) })
	send := func(step string, messages int) {
		t.Helper()
		if _, err := pusher.SendDue(t.Context()); err != nil || len(apple.messages) != messages {
			t.Fatalf("%s: sent %d messages, want %d; error %v", step, len(apple.messages), messages, err)
		}
	}
	job := f.job(f.builder, "active")
	moved := f.ask(job, map[string]any{"question": "Which look?", "held_step": "Paint"})
	apple.during = func() {
		f.want(f.agent("PATCH", "/jobs/"+job+"/questions/"+moved, f.builder, map[string]any{"expected_revision": 1, "action": "send_to", "for_user": "Kim"}), 200, "")
	}
	send("sent on to Kim while the first was leaving", 2)

	// Apple says an old subscription is gone, while the phone subscribes again.
	f.ask(job, map[string]any{"question": "Which font?", "held_step": "Font"})
	apple.status = 410
	apple.during = func() {
		renewed, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Error(err)
			return
		}
		apple.key, apple.status = renewed, 201
		f.want(f.browse(user, "POST", "/api/v1/projects/"+f.project+"/question-devices", apple.subscription(false)), 200, "")
	}
	send("subscribed again while the old one was refused", 4)
	f.ask(job, map[string]any{"question": "What name?", "held_step": "Rename"})
	f.ask(job, map[string]any{"question": "What price?", "held_step": "Price"})
	apple.during = func() {
		if _, err := f.store.DB().Exec(`UPDATE grants SET can_write=0 WHERE credential_id IN (SELECT c.id FROM credentials c JOIN user_devices d ON d.principal_id=c.principal_id)`); err != nil {
			t.Error(err)
		}
	}
	send("Kim lost access after the first", 5)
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
