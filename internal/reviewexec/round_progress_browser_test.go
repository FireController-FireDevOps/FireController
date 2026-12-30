package reviewexec

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

const browserProgressView = "browser-v1"
const stagedProgressView = "stages&include_activity_evidence=true&include_source_retry=true&include_reply_wait=true&include_queued_since=true&include_deployment_draining=true&include_hosted_cooldown=true&include_chat_limit=true&include_unreadable=true&include_confirmed_start=true&include_queue_place=true"

func privateProgressRead(t *testing.T, f *attemptFixture) func(view, tag string) *httptest.ResponseRecorder {
	t.Helper()
	login := httptest.NewRequest("POST", "http://localhost/api/v1/projects/"+attemptProject+"/browser-session", nil)
	login.SetPathValue("project_id", attemptProject)
	login.Header.Set("Authorization", "Bearer "+f.reader)
	login.Header.Set("X-FC-Instance", f.store.InstanceID())
	id := strings.Repeat("b", 32)
	_, cookie, err := f.store.CreateBrowserSession(login, id)
	if err != nil {
		t.Fatal(err)
	}
	return func(view, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://localhost"+roundProgressPath(attemptProject)+"?pull_numbers=2,3&view="+view, nil)
		r.Header.Set("X-FC-Browser-Session", id)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		r.Header.Set(operationWaitHeader, "5")
		r.Header.Set(reviewQueueDetailsHeader, "v3")
		r.Header.Set(reviewFixStatusHeader, "v2")
		r.Header.Set(subagentFindingsHeader, "1")
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		return w
	}
}

func TestBrowserRoundProgress(t *testing.T) {
	f := roundFixture(t)
	read := privateProgressRead(t, f)
	original := read(stagedProgressView, "")
	first := read(browserProgressView, "")
	var a, b RoundProgress
	if original.Code != 200 || first.Code != 200 || json.Unmarshal(original.Body.Bytes(), &a) != nil || json.Unmarshal(first.Body.Bytes(), &b) != nil || a.EvaluatedAt == "" || b.EvaluatedAt != "" {
		t.Fatal(original.Code, first.Code, first.Body.String())
	}
	a.EvaluatedAt = ""
	if !reflect.DeepEqual(a, b) {
		t.Fatal("the browser lost stage details")
	}
	tag := first.Header().Get("ETag")
	same := read(browserProgressView, tag)
	if tag == "" || same.Code != 304 || same.Body.Len() != 0 || same.Header().Get("ETag") != tag {
		t.Fatal(same.Code, same.Header())
	}
	for _, w := range []*httptest.ResponseRecorder{first, same} {
		if _, err := time.Parse(time.RFC3339Nano, w.Header().Get("X-FC-Evaluated-At")); err != nil || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Header())
		}
	}
	roundGrant(t, f, 2, "cli", 0, 1, 4, "browser-progress")
	changed := read(browserProgressView, tag)
	if changed.Code != 200 || changed.Header().Get("ETag") == tag || json.Unmarshal(changed.Body.Bytes(), &b) != nil || b.Items[0].Channels[1].Maximum != 4 {
		t.Fatal("missed a changed grant")
	}
	if read(browserProgressView+"&include_queue_place=true", tag).Code != 400 || f.request("GET", roundProgressPath(attemptProject)+"?pull_numbers=2&view=browser-v1", f.reader, "", "").Code != 400 {
		t.Fatal("accepted an ambiguous or non-browser selection")
	}
	if _, err := f.store.DB().Exec(`UPDATE credentials SET revoked=1 WHERE id='exec-reader-cred'`); err != nil {
		t.Fatal(err)
	}
	if denied := read(browserProgressView, changed.Header().Get("ETag")); denied.Code != 401 && denied.Code != 403 {
		t.Fatal("revalidation bypassed revocation", denied.Code)
	}
}

func TestWebsiteTrafficRoundCost(t *testing.T) {
	if os.Getenv("FC_TRAFFIC_COST") != "1" {
		t.Skip("set FC_TRAFFIC_COST=1")
	}
	read := privateProgressRead(t, roundFixture(t))
	tag := read(browserProgressView, "").Header().Get("ETag")
	for _, c := range []struct {
		name, view, tag string
		code            int
	}{
		{"original", stagedProgressView, "", 200}, {"first", browserProgressView, "", 200}, {"unchanged", browserProgressView, tag, 304},
	} {
		result := testing.Benchmark(func(b *testing.B) {
			for b.Loop() {
				if read(c.view, c.tag).Code != c.code {
					b.Fatal("progress read failed")
				}
			}
		})
		t.Logf("%s %d bytes %s %s", c.name, read(c.view, c.tag).Body.Len(), result.String(), result.MemString())
	}
}
