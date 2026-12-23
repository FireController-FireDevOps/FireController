package pagepicturemodel

import "testing"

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
