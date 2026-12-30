package reviewexec

import "testing"

func TestReviewReadOrder(t *testing.T) {
	f := newHTTPFixture(t)
	for _, suffix := range []string{
		"next", "scheduling", "execution/configuration",
		"publications/bad", "source-refreshes/bad", "evidence/bad/policy",
	} {
		t.Run(suffix, func(t *testing.T) {
			path := "/api/v1/projects/" + attemptProject + "/reviews/" + suffix + "?unknown=1"
			evidenceHTTPRequire(t, f.request("GET", path, "", "", ""), 401, "unauthorized")
			evidenceHTTPRequire(t, f.request("GET", path, f.other, "", ""), 403, "forbidden")
			evidenceHTTPRequire(t, f.request("GET", path, f.reader, "", ""), 400, "validation_failed")
		})
	}
}
