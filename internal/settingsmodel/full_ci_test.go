package settingsmodel

import (
	"encoding/json"
	"testing"
)

func TestDecodedFullCINameMatchesPrimaryValidation(t *testing.T) {
	more, _ := Lookup(FullCIMore)
	label, _ := Lookup(FullCILabel)
	status, _ := Lookup(FullCIStatus)
	for _, tc := range []struct {
		name, encoded string
		valid         bool
	}{
		{"nul", `"run\u0000ci"`, false},
		{"tab", `"run\tci"`, false},
		{"newline", `"run\nci"`, false},
		{"del", `"run\u007fci"`, false},
		{"c1", `"run\u0085ci"`, false},
		{"ordinary", `"Run full CI / Build"`, true},
		{"unicode", `"Build ✓ / café"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded string
			if err := json.Unmarshal([]byte(tc.encoded), &decoded); err != nil {
				t.Fatal(err)
			}
			if label.ValidValue(decoded) != tc.valid || status.ValidValue(decoded) != tc.valid {
				t.Fatal("primary descriptor validation changed")
			}
			for _, list := range []string{
				`[{"workflow":"ci.yml","label":` + tc.encoded + `,"status":"CI"}]`,
				`[{"workflow":"ci.yml","label":"run-ci","status":` + tc.encoded + `}]`,
			} {
				_, err := ParseFullCISets(list)
				if (err == nil) != tc.valid || more.ValidValue(list) != tc.valid {
					t.Errorf("additional full-CI names disagree with primary descriptors for %s", tc.name)
				}
			}
		})
	}
	if !label.ValidValue("") || !status.ValidValue("") || !more.ValidValue("") {
		t.Fatal("empty primary/reset settings should remain valid")
	}
	for _, list := range []string{
		`[{"workflow":"ci.yml","label":"","status":"CI"}]`,
		`[{"workflow":"ci.yml","label":"run-ci","status":""}]`,
	} {
		if _, err := ParseFullCISets(list); err == nil || more.ValidValue(list) {
			t.Fatal("accepted empty individual additional name")
		}
	}
}
