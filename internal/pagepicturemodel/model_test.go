package pagepicturemodel

import (
	"strings"
	"testing"
)

func TestPathTakesAnyPageOfTheProjectAndNothingElse(t *testing.T) {
	for page, want := range map[string]string{
		"delivery": "/projects/p", "delivery#queue": "/projects/p#queue", "jobs": "/projects/p/jobs", "jobs/job_1": "/projects/p/jobs/job_1",
		"reviews/pulls/12": "/projects/p/reviews/pulls/12", "settings?section=how-you-work": "/projects/p/settings?section=how-you-work",
		"search?q=two words&kind=job": "/projects/p/search?kind=job&q=two+words", "search?q=%2F..%2Fx": "/projects/p/search?q=%2F..%2Fx",
		"a-page-added-later/x": "/projects/p/a-page-added-later/x",
		"":                     "", "/projects/other": "", "/oauth/apps": "", "../other": "", "jobs/../../other": "", "jobs/%2e%2e": "", "jobs//x": "", "jobs/": "",
		"https://example.invalid": "", "//example.invalid": "", "jobs\\x": "", "jobs?": "", "jobs?a;b": "", "jobs?q=%zz": "", "jobs#a/b": "", "jobs#": "",
		"search?q=" + strings.Repeat("a", MaxPageBytes): "",
	} {
		if got, ok := (Request{Page: page, Size: "desktop"}).Path("p"); got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", page, got, ok, want)
		}
	}
	for _, refused := range []Request{
		{Page: "jobs", Size: "wide"}, {Page: "jobs", Size: "phone", ScrollTo: strings.Repeat("a", MaxScrollBytes+1)},
		{Page: "jobs", Size: "phone", ScrollTo: " "}, {Page: "jobs", Size: "phone", ScrollTo: "\xff"},
	} {
		if _, ok := refused.Path("p"); ok {
			t.Errorf("accepted %+v", refused)
		}
	}
	if _, ok := (Request{Page: "jobs", Size: "phone"}).Path("../p"); ok {
		t.Error("unsafe project accepted")
	}
}
