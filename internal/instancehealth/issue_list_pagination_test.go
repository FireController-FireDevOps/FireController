package instancehealth_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestHealthIssueListOptInKeysetPages(t *testing.T) {
	f := setup(t)
	id := func(n int) string { return fmt.Sprintf("health_issue_%032x", n) }
	stamp := "2026-12-19T12:00:00Z"
	for n := 1; n <= 104; n++ {
		kind, state, resolved := "controller_fault", "open", ""
		switch n {
		case 102, 103:
			state, resolved = "resolved", stamp
		case 104:
			kind = "review_blocked"
		}
		_, err := f.store.DB().Exec(`INSERT INTO instance_health_issues
			(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,
			reminders,last_reminder_at,last_push_at,clear_pushed_at)
			VALUES (?,?,?,'warning',?,?,?,1,'',?,'','',0,'','','')`, id(n), kind, fmt.Sprint(n), state, stamp, stamp, resolved)
		if err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v1/projects/" + f.home + "/health/issues"
	read := func(query string) instancehealth.IssueList {
		t.Helper()
		w := f.do(http.MethodGet, path+"?"+query, f.admin, "", nil)
		var out instancehealth.IssueList
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.Visible {
			t.Fatalf("page %d: %s", w.Code, w.Body.String())
		}
		return out
	}
	first := read("pagination=cursor-v1&state=all&limit=100")
	var expected []string
	for n := 103; n >= 102; n-- {
		expected = append(expected, id(n))
	}
	for n := 101; n >= 4; n-- {
		expected = append(expected, id(n))
	}
	ids := func(list instancehealth.IssueList) []string {
		out := make([]string, 0, len(list.Issues))
		for _, item := range list.Issues {
			out = append(out, item.ID)
		}
		return out
	}
	if first.Page == nil || !first.Page.HasMore || first.Page.NextCursor == "" || !slices.Equal(ids(first), expected) {
		t.Fatalf("first page did not respect state/tie/lookahead order: %#v", first.Page)
	}
	cursor := url.QueryEscape(first.Page.NextCursor)
	last := read("pagination=cursor-v1&state=all&limit=3&cursor=" + cursor)
	if last.Page == nil || last.Page.HasMore || last.Page.NextCursor != "" || !slices.Equal(ids(last), []string{id(3), id(2), id(1)}) {
		t.Fatalf("exact-full terminal page reported another page: %#v %v", last.Page, ids(last))
	}
	open := read("pagination=cursor-v1&limit=100")
	if open.Page == nil || !open.Page.HasMore || len(open.Issues) != 100 || open.Issues[0].ID != id(101) || open.Issues[99].ID != id(2) {
		t.Fatalf("open filter or ordering changed: %#v", open.Page)
	}
	for _, query := range []string{"pagination=cursor-v1&cursor=" + cursor, "pagination=cursor-v1&stuck_work=true", "cursor=" + cursor} {
		w := f.do(http.MethodGet, path+"?"+query, f.admin, "", nil)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("incompatible list options were accepted: %d", w.Code)
		}
	}
	for _, query := range []string{"state=all&limit=100", "stuck_work=true"} {
		if legacy := read(query); legacy.Page != nil {
			t.Fatal("legacy list gained paging metadata")
		}
	}
}
