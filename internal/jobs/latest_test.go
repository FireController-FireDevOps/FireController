package jobs_test

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestProjectLatestActive(t *testing.T) {
	a, project, token, _, _ := progressFixture(t)
	path := "/api/v1/projects/" + project + "/jobs"
	for i := 1; i < 18; i++ {
		title := fmt.Sprintf("active-%d", i)
		progressOK(t, a.call("POST", path, token, title, map[string]any{"title": title, "brief": "Job brief", "status": "active"}), 201)
	}
	read := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path+"?"+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-FC-Job-Finish", "1")
		req.Header.Set("X-FC-Job-Closing", "1")
		w := httptest.NewRecorder()
		a.mux.ServeHTTP(w, req)
		return w
	}
	type item struct {
		ID   string
		Work struct {
			At string `json:"last_moved_at"`
		}
	}
	type result struct {
		Items  []item
		Count  int `json:"page_count"`
		Cursor string
	}
	var cursor string
	for _, count := range []int{8, 8, 2} {
		q := "status=active&limit=8"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		var full, latest result
		decodeResponse(t, read(q), &full)
		decodeResponse(t, read(q+"&view=latest"), &latest)
		slices.SortStableFunc(full.Items, func(a, b item) int { return strings.Compare(b.Work.At, a.Work.At) })
		if len(full.Items) != count || latest.Count != count || !slices.Equal(latest.Items, full.Items[:min(5, count)]) || (latest.Cursor == "") != (full.Cursor == "") || latest.Items[0].Work.At == "" {
			t.Fatalf("full=%+v latest=%+v", full, latest)
		}
		cursor = latest.Cursor
	}
	if cursor != "" || read("status=open&view=latest").Code != 400 || read("status=active&view=other").Code != 400 {
		t.Fatal("bad boundary or unsupported projection")
	}
	if os.Getenv("FC_TRAFFIC_COST") == "1" {
		for _, suffix := range []string{"", "&view=latest"} {
			q := "status=active&limit=100" + suffix
			sample := read(q)
			cost := testing.Benchmark(func(b *testing.B) {
				for b.Loop() {
					if read(q).Code != 200 {
						b.Fatal("read failed")
					}
				}
			})
			t.Logf("%q %d bytes %s %s", suffix, sample.Body.Len(), cost.String(), cost.MemString())
		}
	}
}
