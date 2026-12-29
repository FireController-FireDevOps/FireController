package mcpadapter

import (
	"fmt"
	"math"
	"testing"
)

func TestSettingParserGuards(t *testing.T) {
	const key = `{"key":"settings.review.auto_restack","scope":"project","idempotency_key":"original","expected_revision":2`
	args, err := settingArguments("setting_set", []byte(key+`,"value":"on"}`))
	if err != nil || args.setting.Value != "on" || args.key != "original" || *args.setting.ExpectedRevision != 2 {
		t.Fatal(args, err)
	}
	for _, suffix := range []string{`}`, `,"value":null}`, `,"value":"on","expected_revision":3}`, `,"value":"on","other":false}`} {
		if _, err := settingArguments("setting_set", []byte(key+suffix)); err == nil {
			t.Fatal(suffix)
		}
	}
	if _, err := settingArguments("setting_reset", []byte(key+`,"value":"on"}`)); err == nil {
		t.Fatal("reset accepted value")
	}
}

func TestSettingWriteRevisionBounds(t *testing.T) {
	for _, def := range settingDefinitions() {
		if !settingWrite(def.name) {
			continue
		}
		t.Run(def.name, func(t *testing.T) {
			props := def.schema["properties"].(map[string]any)
			revision := props["expected_revision"].(map[string]any)
			if revision["minimum"] != 0 || revision["maximum"] != int64(math.MaxInt64-1) {
				t.Fatal(revision)
			}
			value := ""
			if def.name == "setting_set" {
				value = `,"value":"on"`
			}
			for _, n := range []int64{-1, 0, math.MaxInt64 - 1, math.MaxInt64} {
				body := fmt.Sprintf(`{"key":"settings.review.auto_restack","scope":"project","idempotency_key":"original","expected_revision":%d%s}`, n, value)
				args, err := settingArguments(def.name, []byte(body))
				valid := n >= 0 && n < math.MaxInt64
				if (err == nil) != valid || valid && (args.setting.ExpectedRevision == nil || *args.setting.ExpectedRevision != n) {
					t.Fatalf("revision %d: %+v %v", n, args, err)
				}
			}
		})
	}
}
