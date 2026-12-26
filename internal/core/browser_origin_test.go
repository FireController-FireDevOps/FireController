package core

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBrowserSessionOriginRequiresActualExactServingOrigin(t *testing.T) {
	for _, test := range []struct {
		name, host, origin, site string
		required, valid          bool
	}{
		{"optional_absent", "localhost", "", "", false, true},
		{"required_absent", "localhost", "", "", true, false},
		{"loopback", "localhost:41574", "http://localhost:41574", "same-origin", true, true},
		{"loopback_ipv6", "[::1]:41574", "http://[::1]:41574", "same-origin", true, true},
		{"proxy_https", "controller.example", "https://controller.example", "same-origin", true, true},
		{"proxy_http", "controller.example", "http://controller.example", "same-origin", true, false},
		{"port", "localhost:41574", "http://localhost", "same-origin", true, false},
		{"cross_site", "localhost", "http://localhost", "cross-site", true, false},
		{"same_site_other_origin", "controller.example", "https://sibling.example", "same-site", true, false},
		{"null", "localhost", "null", "", true, false},
		{"path", "localhost", "http://localhost/", "", true, false},
		{"user", "localhost", "http://user@localhost", "", true, false},
		{"query", "localhost", "http://localhost?", "", true, false},
		{"fragment", "localhost", "http://localhost#", "", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://"+test.host+"/", nil)
			if test.origin != "" {
				r.Header.Set("Origin", test.origin)
			}
			if test.site != "" {
				r.Header.Set("Sec-Fetch-Site", test.site)
			}
			r.Header.Set("X-Forwarded-Host", "localhost")
			r.Header.Set("X-Forwarded-Proto", "http")
			err := BrowserSessionOrigin(r, test.required)
			if (err == nil) != test.valid {
				t.Fatal("origin boundary mismatch", err)
			}
		})
	}
	for _, header := range []string{"Origin", "Sec-Fetch-Site"} {
		r := httptest.NewRequest("POST", "http://localhost/", nil)
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Add(header, r.Header.Get(header))
		browserCoreCode(t, BrowserSessionOrigin(r, true), "forbidden")
	}
}

func TestBrowserSessionMutationAllowlistDoesNotGrowWithOtherHandlers(t *testing.T) {
	for _, test := range []struct {
		method, tail string
		allowed      bool
	}{
		{"POST", "messages", true}, {"POST", "page-questions", true}, {"PUT", "page-questions", false}, {"POST", "page-questions/read", true}, {"POST", "page-questions/conv_123", false},
		{"POST", "my-questions/question_123/answers", true}, {"POST", "my-questions/question_123", false}, {"PUT", "my-questions/question_123/answers", false},
		{"POST", "my-profile", true}, {"PUT", "my-profile", false}, {"POST", "people", false}, {"POST", "question-devices", true}, {"POST", "question-devices/device_123/remove", true}, {"POST", "question-devices/device_123", false}, {"PUT", "question-devices", false},
		{"POST", "jobs/job_123/questions", false}, {"PATCH", "jobs/job_123/questions/question_123", false}, {"POST", "messages/msg_123/seen", true}, {"POST", "messages/msg_123/ack", true}, {"PUT", "presentation", true},
		{"POST", "jobs", false}, {"PUT", "jobs/job_123", false}, {"PUT", "jobs/job_123/visitors", false}, {"POST", "workers", false},
		{"POST", "credentials", false}, {"POST", "publication", false}, {"POST", "review-source/refresh", false},
		{"POST", "messages/msg_123/delete", false}, {"DELETE", "messages/msg_123", false},
		{"POST", "messages/msg_123/ack/extra", false}, {"PUT", "presentation/history", false},
		{"PATCH", "presentation", false}, {"POST", "browser-session", false},
		{"POST", "health/issues/health_issue_0123456789abcdef0123456789abcdef/resolve", true},
		{"POST", "health/issues/health_issue_invalid/resolve", false},
		{"POST", "health/issues/health_issue_0123456789abcdef0123456789abcdef/resolve/extra", false},
		{"PUT", "health/issues/health_issue_0123456789abcdef0123456789abcdef/resolve", false},
		{"PUT", "roles/coordinator", true}, {"PUT", "roles/Coordinator", false}, {"PUT", "roles", false}, {"PUT", "roles/coordinator/history", false}, {"POST", "roles/coordinator", false}, {"DELETE", "roles/coordinator", false},
		{"PUT", "workers/worker_123/role-brief", true}, {"PUT", "workers/worker_123/role-brief/extra", false}, {"POST", "workers/worker_123/role-brief", false}, {"PUT", "workers/worker_123", false},
		{"PUT", "workers/worker_123/pause", false}, {"PUT", "workers/worker_123/primary-job", false}, {"PUT", "workers/worker_123/wake-location", false},
		{"POST", "health/test-push", false}, {"PUT", "health/settings", false},
	} {
		r := httptest.NewRequest(test.method, "http://localhost/api/v1/projects/project/"+test.tail, nil)
		if browserMutationAllowed(r, "project") != test.allowed || browserMutationAllowed(r, "other") {
			t.Fatalf("unexpected cookie route admission: %s %s", test.method, test.tail)
		}
	}
}

func TestQueueSortingBrowserRouteIsNarrow(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		allowed      bool
	}{
		{http.MethodPost, "reviews/queue-sorting", false},
		{http.MethodPost, "reviews/scheduling", false},
		{http.MethodPut, "settings/settings.review.queue_sort", true},
		{http.MethodPut, "settings/settings.review.automatic_hosted", true},
		{http.MethodPut, "settings/settings.review.summary_posts", true},
		{http.MethodPut, "settings/settings.inbox.reminder_first_seconds", true},
		{http.MethodPut, "settings/settings.review.cli_slots", false},
		{http.MethodPut, "settings/settings.wake.routine_interval_seconds.worker_0123456789abcdef0123456789abcdef", false},
		{http.MethodPut, "settings/settings.unknown", false},
		{http.MethodPost, "reviews/queue-priority", true},
		{http.MethodPost, "reviews/queue-sorting/history", false},
		{http.MethodPut, "reviews/queue-priority", false},
		{http.MethodPost, "reviews/execution/configuration", false},
		{http.MethodPost, "reviews/pulls/12/merge", true},
		{http.MethodPost, "reviews/pulls/012/merge", false},
		{http.MethodPost, "reviews/pulls/0/merge", false},
		{http.MethodPost, "reviews/pulls/12/merge/extra", false},
		{http.MethodPut, "reviews/pulls/12/merge", false},
		{http.MethodPost, "reviews/rounds/12/hosted", true},
		{http.MethodPost, "reviews/rounds/12/cli", true},
		{http.MethodPost, "reviews/rounds/12/subagent", false},
		{http.MethodPost, "reviews/rounds/012/cli", false},
		{http.MethodPost, "reviews/rounds/0/cli", false},
		{http.MethodPost, "reviews/rounds/12/cli/extra", false},
		{http.MethodPut, "reviews/rounds/12/cli", false},
	} {
		r := httptest.NewRequest(tc.method, "http://localhost/api/v1/projects/project/"+tc.path, nil)
		if got := browserMutationAllowed(r, "project"); got != tc.allowed || browserMutationAllowed(r, "other") {
			t.Fatal(tc.method, tc.path, got)
		}
	}
}
