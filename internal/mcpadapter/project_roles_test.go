package mcpadapter

import (
	"encoding/json"
	"strings"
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

func TestProjectRoleHolderUsesRetainedWorkerContract(t *testing.T) {
	for _, test := range []struct {
		worker string
		valid  bool
	}{
		{"retained%worker", true}, {strings.Repeat("w", 256), true}, {"", true},
		{" worker", false}, {"worker ", false}, {strings.Repeat("w", 257), false},
	} {
		raw, err := json.Marshal(map[string]any{"role": "contact", "worker_id": test.worker, "expected_revision": 0, "idempotency_key": "same"})
		if err != nil {
			t.Fatal(err)
		}
		args, err := projectRoleArguments("project_role_set", raw)
		if (err == nil) != test.valid || test.valid && args.projectRole.WorkerID != test.worker {
			t.Fatalf("holder %q: %+v %v", test.worker, args.projectRole, err)
		}
	}
	for _, name := range []string{"worker_role_read", "worker_role_replace"} {
		raw := map[string]any{"worker_id": "retained%worker"}
		if name == "worker_role_replace" {
			raw["body"] = ""
			raw["expected_revision"] = 0
			raw["idempotency_key"] = "same"
		}
		data, _ := json.Marshal(raw)
		if _, err := projectRoleArguments(name, data); err == nil {
			t.Fatalf("%s broadened route selector", name)
		}
	}
}
