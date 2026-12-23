package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestProjectRoleToolStrictArguments(t *testing.T) {
	for _, test := range []struct {
		name, raw string
		valid     bool
	}{
		{"project_roles_list", `{}`, true},
		{"worker_role_read", `{"worker_id":"worker_a"}`, true},
		{"worker_role_replace", `{"expected_revision":0,"idempotency_key":"same","body":""}`, true},
		{"worker_role_replace", `{"expected_revision":0,"idempotency_key":"same","body":null}`, false},
		{"worker_role_replace", `{"expected_revision":0,"idempotency_key":"same","body":"x","target_project":"foreign"}`, false},
		{"project_role_set", `{"role":"contact","expected_revision":1,"worker_id":"","idempotency_key":"same"}`, true},
		{"project_role_set", `{"role":"contact","expected_revision":1,"worker_id":null,"idempotency_key":"same"}`, false},
		{"project_role_set", `{"role":"contact","expected_revision":-1,"worker_id":"worker_a","idempotency_key":"same"}`, false},
		{"project_role_history", `{"role":"contact","limit":100}`, true},
		{"project_role_history", `{"role":"contact","limit":101}`, false},
	} {
		_, err := projectRoleArguments(test.name, json.RawMessage(test.raw))
		if (err == nil) != test.valid {
			t.Fatal(test, err)
		}
	}
}
