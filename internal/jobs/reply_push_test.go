package jobs_test

import (
	"crypto/ecdh"
	"crypto/rand"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestAgentsReplyNotifiesWhoeverWrote(t *testing.T) {
	f := newMessageFixture(t)
	sam, kim := f.person(samLogin, "Sam"), f.person(kimLogin, "Kim")
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	apple := &phone{t: t, key: key, auth: []byte("sixteen-byte-key"), status: 201}
	f.want(f.browse(sam, "POST", "/api/v1/projects/"+f.project+"/question-devices", apple.subscription(false)), 200, "")
	pusher := jobs.NewQuestionPusher(f.store, &http.Client{Transport: apple}, func(err error) { t.Error(err) })
	send := func(step string, messages int) time.Time {
		t.Helper()
		next, err := pusher.SendDue(t.Context())
		if err != nil || len(apple.messages) != messages {
			t.Fatalf("%s: sent %d messages, want %d; error %v", step, len(apple.messages), messages, err)
		}
		return next
	}
	exec := func(query string) {
		t.Helper()
		if _, err := f.store.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	due := func() { t.Helper(); exec(`UPDATE reply_pushes SET due_at=0`) }

	job := f.job(f.builder, "active")
	f.ask(job, map[string]any{"question": "Which look?", "held_step": "Paint"})
	send("a question goes straight away", 1)
	asked := f.write(sam, job, "How far is it?", "")
	send("a message to an agent", 1)

	// Replies close together make one notification, with the newest.
	f.reply(f.builder, asked.ID, "Halfway")
	first := send("a reply waits for others", 1)
	newest := f.reply(f.builder, asked.ID, "**Done.** See [the page](https://example.org/x)")
	if again := send("a second reply joins it", 1); first.IsZero() || !again.Equal(first) {
		t.Fatalf("due %v, then %v", first, again)
	}
	due()
	send("both at once", 2)
	message := apple.messages[1]
	notification := message["notification"].(map[string]any)
	if message["app_badge"] != "1" || notification["app_badge"] != "1" || notification["tag"] != newest || notification["body"] != "Done. See the page" ||
		!strings.HasPrefix(notification["title"].(string), "builder replied (") || !strings.HasSuffix(notification["navigate"].(string), "/inbox#"+asked.ConversationID) {
		t.Fatalf("message: %v", message)
	}
	due()
	send("only once", 2)

	// One that arrives while another is leaving gets its own.
	f.reply(f.builder, asked.ID, "One more thing")
	due()
	apple.during = func() { f.reply(f.builder, asked.ID, "And another") }
	send("the first of the two", 3)
	due()
	send("the one that came meanwhile", 4)

	// With both queues populated, either can set the next wake time.
	f.ask(job, map[string]any{"question": "Which size?", "held_step": "Resize"})
	exec(`UPDATE question_pushes SET due_at=unixepoch()+3600`)
	f.reply(f.builder, asked.ID, "Quick update")
	replyAt := send("reply is first", 4)
	if replyAt.IsZero() || replyAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("a later question hid an earlier reply: %v", replyAt)
	}
	exec(`UPDATE question_pushes SET due_at=0`)
	if next := send("question is due now", 5); !next.Equal(replyAt) {
		t.Fatalf("reply time moved after sending a question: %v, want %v", next, replyAt)
	}

	// A reply that is read first is not news, and nor is anyone else's.
	f.reply(f.builder, asked.ID, "Never mind")
	var unread []string
	for _, question := range f.replies(sam).Replies[0].Questions {
		for _, reply := range question.Replies {
			if reply.Unread {
				unread = append(unread, reply.ID)
			}
		}
	}
	f.want(f.browse(sam, "POST", f.pages()+"/read", map[string]any{"project_id": f.project, "conversation_id": asked.ConversationID, "reply_ids": unread}), 200, "")
	other := f.write(kim, job, "And for me?", "")
	f.reply(f.builder, other.ID, "Yes")
	due()
	send("read already, or somebody else's", 5)

	// Access counts when it leaves, not only when the reply came.
	f.reply(f.builder, asked.ID, "Too late")
	exec(`UPDATE grants SET can_write=0 WHERE credential_id IN (SELECT c.id FROM credentials c JOIN user_devices d ON d.principal_id=c.principal_id)`)
	due()
	if next := send("Sam lost access", 5); !next.IsZero() {
		t.Fatalf("something is left to send at %v", next)
	}
}
