package mcpadapter

import "testing"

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
