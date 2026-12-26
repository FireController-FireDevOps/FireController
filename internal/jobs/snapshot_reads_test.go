package jobs_test

import "testing"

func TestSnapshotReadChecksScopeAndQueryBeforeLookup(t *testing.T) {
	a, project, token, _, base := progressFixture(t)
	for _, path := range []string{base + "/summary", base + "/files/missing", "/api/v1/projects/" + project + "/people"} {
		primaryError(t, a.call("GET", path+"?extra", "", "", nil), 401, "unauthorized")
		primaryError(t, a.call("GET", path+"?extra", token, "", nil), 400, "invalid_query")
	}
}
