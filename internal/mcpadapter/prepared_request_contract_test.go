package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestPreparedSettingClearRequiresString(t *testing.T) {
	const prefix = `{"key":"settings.review.integration_branch","scope":"project","idempotency_key":"key","expected_revision":0`
	for _, tc := range []struct {
		suffix, want string
		valid        bool
	}{
		{`,"value":""}`, "", true},
		{`,"value":"develop"}`, "develop", true},
		{`,"value":null}`, "", false},
		{`,"value":42}`, "", false},
		{`}`, "", false},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			args, err := settingArguments("setting_set", json.RawMessage(prefix+tc.suffix))
			if (err == nil) != tc.valid || tc.valid && args.setting.Value != tc.want {
				t.Fatalf("value=%q, err=%v", args.setting.Value, err)
			}
		})
	}
}

func TestPreparedWorkStyleClearRequiresString(t *testing.T) {
	prefix := `{"style":"develop","amount":"standard","basis":"` + strings.Repeat("a", 64) + `","idempotency_key":"key"`
	const key = "settings.review.auto_restack"
	for _, tc := range []struct {
		suffix, want   string
		present, valid bool
	}{
		{`,"changes":{"` + key + `":""}}`, "", true, true},
		{`,"changes":{"` + key + `":"on"}}`, "on", true, true},
		{`,"changes":{"` + key + `":null}}`, "", false, false},
		{`,"changes":{"` + key + `":false}}`, "", false, false},
		{`,"changes":{}}`, "", false, true},
		{`}`, "", false, true},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			args, err := parseWorkStyle(workStyleSet, json.RawMessage(prefix+tc.suffix))
			got, present := args.workStyle.request.Changes[key]
			if (err == nil) != tc.valid || tc.valid && (present != tc.present || got != tc.want) {
				t.Fatalf("value=%q, present=%v, err=%v", got, present, err)
			}
		})
	}
}

func TestPreparedReviewFollowingKeySchemaMatchesParser(t *testing.T) {
	found := false
	for _, def := range followingDefinitions() {
		if def.name != "review_following_update" {
			continue
		}
		found = true
		input, err := json.Marshal(def.schema)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err = json.Unmarshal(input, &schema); err != nil {
			t.Fatal(err)
		}
		rule, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			key   string
			valid bool
		}{
			{"key", true}, {"!", true}, {"with spaces", true}, {"--literal=value", true},
			{strings.Repeat("x", 128), true}, {strings.Repeat("x", 129), false},
			{"", false}, {" ", false}, {" key", false}, {"key ", false}, {"pr-é", false},
			{"key\n", false}, {"interior\ttab", false}, {"key\x7f", false},
		} {
			t.Run(tc.key, func(t *testing.T) {
				raw, err := json.Marshal(map[string]any{"pull_number": 7, "expected_revision": 0, "following": false, "idempotency_key": tc.key})
				if err != nil {
					t.Fatal(err)
				}
				var instance any
				if err = json.Unmarshal(raw, &instance); err != nil {
					t.Fatal(err)
				}
				args, parsed := followingArguments(def.name, raw)
				if schemaErr := rule.Validate(instance); (schemaErr == nil) != tc.valid || (parsed == nil) != tc.valid || tc.valid && args.key != tc.key {
					t.Fatalf("schema=%v parser=%v key=%q", schemaErr, parsed, args.key)
				}
			})
		}
	}
	if !found {
		t.Fatal("review_following_update definition missing")
	}
}
