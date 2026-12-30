package jobs_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestBrowserQuestionCount(t *testing.T) {
	f := newQuestionFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	path := "/api/v1/projects/" + f.project + "/my-questions"
	count := func(who browser, want int) {
		t.Helper()
		w := f.want(f.browse(who, "GET", path+"?view=count", nil), 200, "")
		if w.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(w.Body.String()) != fmt.Sprintf(`{"needs_answer_count":%d}`, want) || f.inbox(who).Count != want {
			t.Fatalf("expected just the private count %d, got %s", want, w.Body)
		}
	}
	job := f.job(f.builder, "active")
	f.ask(job, map[string]any{"question": "Sam's call?", "held_step": "Paint", "for_user": "Sam"})
	shared := f.ask(job, map[string]any{"question": "Which one?", "held_step": "Post", "for_user": "everyone"})
	count(sam, 2)
	count(kim, 1)
	f.want(f.answer(kim, shared, 1, "reply", "First"), 200, "")
	count(kim, 0)
	count(sam, 1)
	const readOnly = "synthetic-count-only-reader-token-123"
	f.grant(f.project, readOnly, "read")
	count(f.login(readOnly, f.project), 0)
	f.want(f.call("GET", path+"?view=count", f.admin, "", nil), 403, "browser_session_required")
	for _, suffix := range []string{"?view=", "?view=more", "?view=count&view=count", "?view=count&question_id=" + shared} {
		f.want(f.browse(sam, "GET", path+suffix, nil), 400, "invalid_query")
	}
}

func TestWebsiteTrafficQuestionCost(t *testing.T) {
	if os.Getenv("FC_TRAFFIC_COST") != "1" {
		t.Skip("set FC_TRAFFIC_COST=1")
	}
	f := newQuestionFixture(t)
	user := f.person(samLogin, "Sam")
	base := "/api/v1/projects/" + f.project + "/my-questions"
	for _, size := range []int{0, 10} {
		for range size {
			f.ask(f.job(f.builder, "active"), map[string]any{"question": "Which one?", "held_step": "Post", "detail": strings.Repeat("Example detail. ", 20)})
		}
		for _, suffix := range []string{"", "?view=count"} {
			body := f.want(f.browse(user, "GET", base+suffix, nil), 200, "").Body.Len()
			result := testing.Benchmark(func(b *testing.B) {
				for b.Loop() {
					if f.browse(user, "GET", base+suffix, nil).Code != 200 {
						b.Fatal("read failed")
					}
				}
			})
			t.Logf("%d questions %q %d bytes %s %s", size, suffix, body, result.String(), result.MemString())
		}
	}
}
