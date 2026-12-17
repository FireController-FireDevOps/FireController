package reviewtiers

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTierTableStrictCustomShape(t *testing.T) {
	good := BuiltIn()
	raw, err := json.Marshal(good)
	if err != nil {
		t.Fatal(err)
	}
	var table Table
	if err := json.Unmarshal(raw, &table); err != nil || table != good {
		t.Fatal(table, err)
	}
	for _, bad := range []string{
		string(raw[:len(raw)-1]) + "," + string(raw[1:]),
		strings.Replace(string(raw), `"max_files":40`, `"max_files":10`, 1),
		strings.Replace(string(raw), `"cli_minimum":1,`, "", 1),
		strings.Replace(string(raw), `"cli_minimum":1`, `"cli_minimum":null`, 1),
		strings.Replace(string(raw), `"cli_minimum":1`, `"cli_minimum":1,"cli_minimum":0`, 1),
		strings.Replace(string(raw), `"cli_minimum":1`, `"cli_minimum":2`, 1),
	} {
		if json.Unmarshal([]byte(bad), &table) == nil {
			t.Fatal("accepted invalid bounded table", bad)
		}
	}
}
