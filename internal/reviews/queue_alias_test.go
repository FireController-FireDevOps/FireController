package reviews

import (
	"net/url"
	"reflect"
	"testing"
	"time"
)

func TestQueueWindowActiveAndFinishedIndependent(t *testing.T) {
	f := newAPIFixture(t)
	now := time.Now().UTC()
	var pulls []PullInput
	for n := int64(1); n <= 13; n++ {
		p := samplePull(n, "retained terminal")
		age := time.Duration(14-n) * time.Hour
		if n == 1 {
			age = 72 * time.Hour
		}
		p.MergedAt = now.Add(-age).Format(time.RFC3339Nano)
		pulls = append(pulls, p)
	}
	open := samplePull(14, "open")
	open.State = "open"
	pulls = append(pulls, open)
	f.observe(t, reviewRequest(0, pulls), "queue-aliases")
	a := windowRead(t, f, "?view=active&limit=9")
	if got := windowNumbers(a); !reflect.DeepEqual(got, []int64{13, 12, 11, 10, 9, 8, 7, 6, 5}) || a.HeadPosition == nil || *a.HeadPosition != 10 || !a.HasMore {
		t.Fatalf("active first page: %+v", a)
	}
	z := windowRead(t, f, "?view=active&cursor="+url.QueryEscape(a.Cursor))
	if got := windowNumbers(z); !reflect.DeepEqual(got, []int64{4, 14}) || z.HasMore || z.SnapshotID != a.SnapshotID {
		t.Fatalf("active continuation: %+v", z)
	}
	h := windowRead(t, f, "?view=finished&limit=11")
	if !h.HasMore || h.HeadPosition != nil || len(h.Items) != 11 {
		t.Fatalf("finished first page: %+v", h)
	}
	h2 := windowRead(t, f, "?view=finished&cursor="+url.QueryEscape(h.Cursor))
	if got := windowNumbers(h2); !reflect.DeepEqual(got, []int64{2, 1}) || h2.HasMore || h2.SnapshotID != h.SnapshotID {
		t.Fatalf("finished retained old history: %+v", h2)
	}
	for view, cursor := range map[string]string{"finished": a.Cursor, "merged": h.Cursor, "active": h.Cursor, "recent": a.Cursor} {
		q := "?view=" + view + "&cursor=" + url.QueryEscape(cursor)
		if w := f.call("GET", "/api/v1/projects/"+f.project+"/reviews/queue"+q, f.readToken, "", nil); w.Code != 400 {
			t.Fatalf("view %s accepted an unrelated cursor: %d", view, w.Code)
		}
	}
}

func TestActiveQueueWindowStrictTerminalCutoff(t *testing.T) {
	cutoff := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) string { return cutoff.Add(offset).Format(time.RFC3339Nano) }
	nodes := []queueNode{
		{number: 1, state: "merged", metadata: PullDisplayMetadata{MergedAt: at(-time.Nanosecond)}},
		{number: 2, state: "closed", metadata: PullDisplayMetadata{ClosedAt: at(0)}},
		{number: 3, state: "closed"},
		{number: 4, state: "open"},
	}
	active, _ := activeQueueWindowNodes(nodes, 0, cutoff, "manual")
	if len(active) != 2 || active[0].number != 2 || active[1].number != 4 {
		t.Fatalf("strict active selection: %+v", active)
	}
}
