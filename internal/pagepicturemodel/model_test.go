package pagepicturemodel

import (
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"net/url"
	"strings"
	"testing"
)

func TestPathOnlyBuildsKnownPagesOfTheProject(t *testing.T) {
	for _, tc := range []struct{ page, id, want string }{
		{"delivery", "", "/projects/p"}, {"jobs", "", "/projects/p"}, {"settings", "", "/projects/p/settings"}, {"project", "", ""}, {"review_history", "", ""}, {"job", "job_1", "/projects/p/jobs/job_1"}, {"pull_request", "12", "/projects/p/reviews/pulls/12"},
		{"job", "", ""}, {"jobs", "job_1", ""}, {"job", "../../other", ""}, {"job", "a/b", ""}, {"job", "a?x=1", ""}, {"job", "%2e%2e", ""},
		{"pull_request", "012", ""}, {"pull_request", "x", ""}, {"https://example.invalid", "", ""}, {"", "", ""},
	} {
		if got, ok := (Request{Page: tc.page, ID: tc.id, Size: "desktop"}).Path("p"); got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s %s: %q %v", tc.page, tc.id, got, ok)
		}
	}
	for _, page := range Pages() {
		if _, ok := pages[page]; !ok {
			t.Error("unlisted page", page)
		}
	}
	if len(Pages()) != len(pages) {
		t.Error("a page is missing from the list")
	}
	if _, ok := (Request{Page: "jobs", Size: "wide"}).Path("p"); ok {
		t.Error("unknown size accepted")
	}
	if _, ok := (Request{Page: "jobs", Size: "phone"}).Path("../p"); ok {
		t.Error("unsafe project accepted")
	}
}

func TestPathSupportsRetainedProjectIdentityWithoutRelaxingItemIDs(t *testing.T) {
	for _, id := range []string{"legacy.project,one:old", "release.β", "-old", "a!$&'()*+,;:=@[]^{}|<>`\"", strings.Repeat("🦉", 32), "a\ufeffb", "", ".", "..", "a/b", "a\\b", "a%b", "a?b", "a#b", "a b", "a\t", "a\u0085b", "a\u007fb", "a\u2028b", "\xff", strings.Repeat("🦉", 33)} {
		got, ok := (Request{Page: "job", ID: "job_1", Size: "desktop"}).Path(id)
		want := core.ValidRetainedProjectID(id)
		if ok != want || (ok && got != "/projects/"+url.PathEscape(id)+"/jobs/job_1") {
			t.Errorf("retained project %q: %q %v, want %v", id, got, ok, want)
		}
	}
	if _, ok := (Request{Page: "job", ID: "legacy.project,one:old", Size: "desktop"}).Path("p"); ok {
		t.Fatal("item identity was broadened")
	}
}

func TestWorkerPictureMatchesBrowserWorkerIdentityOnly(t *testing.T) {
	for _, id := range []string{"_legacy_worker", "-legacy-worker", "_", "-", strings.Repeat("_", 128)} {
		got, ok := (Request{Page: "worker", ID: id, Size: "desktop"}).Path("p")
		if !ok || got != "/projects/p/workers/"+id {
			t.Errorf("worker %q: %q %v", id, got, ok)
		}
		for _, page := range []string{"job", "note", "conversation", "pull_request", "review_run"} {
			if _, ok := (Request{Page: page, ID: id, Size: "desktop"}).Path("p"); ok {
				t.Errorf("broadened %s ID %q", page, id)
			}
		}
	}
	for _, id := range []string{"", ".", "..", "a/b", "a\\b", "a%b", "a?b", "a#b", "a b", "a\n", "雪", strings.Repeat("_", 129)} {
		if _, ok := (Request{Page: "worker", ID: id, Size: "desktop"}).Path("p"); ok {
			t.Errorf("accepted unsafe worker ID %q", id)
		}
	}
}
