package jobs_test

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestMissingWakeChatTellsTheCoordinatorOncePerClaim(t *testing.T) {
	a, p, token, w, coordinator, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	base := "/api/v1/projects/" + p
	progressOK(t, a.call("PUT", base+"/roles/coordinator", token, "role", map[string]any{"worker_id": coordinator, "expected_revision": 0}), 200)
	const typo, real = "01a1fb81-dc7a-7f33-bdee-000000000001", "01a1fb81-dc7a-7f33-bdee-000000000002"
	path := base + "/workers/" + w + "/wake-location"
	claim := func(key, target string) {
		t.Helper()
		progressOK(t, a.callWorker("PUT", path, token, w, key, map[string]any{"kind": "codex", "host": "BenDesktop", "target": target}), 200)
	}
	report := func(key, target, want string) {
		t.Helper()
		r := a.call("POST", path+"/missing", token, key, map[string]any{"kind": "codex", "host": "bendesktop", "target": target, "last_target": real})
		progressOK(t, r, 200)
		var got receipt
		decodeResponse(t, r, &got)
		if got.Outcome != want {
			t.Fatalf("%s outcome = %q, want %q", key, got.Outcome, want)
		}
	}
	notices := func() []string {
		t.Helper()
		rows, err := a.store.DB().Query(`SELECT body FROM inbox_messages WHERE recipient_worker_id=? AND origin_kind='controller'`, coordinator)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var bodies []string
		for rows.Next() {
			var body string
			if err := rows.Scan(&body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
		}
		return bodies
	}
	claim("typo", typo)
	report("first", typo, "reported")
	report("restarted-helper", typo, "reported")
	got := notices()
	if len(got) != 1 || !strings.Contains(got[0], "Builder ("+w+")") || !strings.Contains(got[0], typo) || !strings.Contains(got[0], real) || !strings.Contains(got[0], "current approval of the original claim") ||
		!strings.Contains(got[0], "The wake reached the last working chat, "+real+".") {
		t.Fatalf("notices = %q", got)
	}
	claim("fixed", real)
	report("late", typo, "unchanged")
	if got := notices(); len(got) != 1 {
		t.Fatalf("a corrected claim was reported: %q", got)
	}
	claim("typo-again", typo)
	report("second-claim", typo, "reported")
	if got := notices(); len(got) != 2 {
		t.Fatalf("second bad claim: %q", got)
	}
	progressOK(t, a.call("DELETE", path, token, "clear", map[string]any{}), 200)
	const third = "01a1fb81-dc7a-7f33-bdee-000000000003"
	claim("after-clear", third)
	report("third-claim", third, "reported")
	report("third-replay", third, "reported")
	if got := notices(); len(got) != 3 || !strings.Contains(strings.Join(got, " "), third) {
		t.Fatalf("bad claim after clearing the old one got no distinct notice, count %d", len(got))
	}
	claim("missing-again", typo)
	for _, key := range []string{"pending", "pending-again"} {
		progressOK(t, a.call("POST", path+"/missing", token, key, map[string]any{"kind": "codex", "host": "bendesktop", "target": typo}), 200)
	}
	if got := notices(); len(got) != 4 || strings.Count(strings.Join(got, " "), "The wake is pending.") != 1 {
		t.Fatalf("expected one pending notice, got %q", got)
	}
}
