package client

import (
	"net/url"
	"strings"
	"testing"
)

func TestRetainedConnectorProjectPathUsesOneSegment(t *testing.T) {
	const project = "area/\u96ea \U0001f525"
	if !ValidConnectorProjectID(project) {
		t.Fatal("ordinary retained project not accepted")
	}
	bound := appendRequestSegments(url.URL{Scheme: "http", Host: "localhost"}, []string{"api", "v1", "projects", project, "workers"})
	segments := strings.Split(strings.TrimPrefix(bound.EscapedPath(), "/"), "/")
	if len(segments) != 5 || segments[4] != "workers" {
		t.Fatal("retained project did not travel as one escaped path segment")
	}
	if got, err := url.PathUnescape(segments[3]); err != nil || got != project {
		t.Fatalf("retained project did not round-trip: %v", err)
	}
}
