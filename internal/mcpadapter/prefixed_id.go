package mcpadapter

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

var (
	prefixedIDPattern = regexp.MustCompile(`^\^\(([a-z_]+_)\)\?\[a-f0-9\]\{32\}\$$`)
	bareID            = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// prefixedID declares an ID field of exactly one type. Agents often drop the
// type prefix, so the schema also admits the full 32 characters without it.
func prefixedID(prefix string) map[string]any {
	return map[string]any{"type": "string", "minLength": 32, "maxLength": len(prefix) + 32, "pattern": "^(" + prefix + ")?[a-f0-9]{32}$"}
}

// restoreIDPrefixes adds the prefix a prefixedID field declares to a full bare
// ID. Everything else reaches the parser unchanged and is refused there:
// shortened IDs, another type's prefix, and a value that occurs twice.
func restoreIDPrefixes(schema map[string]any, raw json.RawMessage) json.RawMessage {
	properties, _ := schema["properties"].(map[string]any)
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	for name, value := range fields {
		property, _ := properties[name].(map[string]any)
		pattern, _ := property["pattern"].(string)
		declared := prefixedIDPattern.FindStringSubmatch(pattern)
		id := strings.Trim(string(value), `"`)
		if declared == nil || !bareID.MatchString(id) {
			continue
		}
		// Editing the text keeps a duplicate field visible to the parser.
		if quoted := []byte(`"` + id + `"`); bytes.Count(raw, quoted) == 1 {
			raw = bytes.Replace(raw, quoted, []byte(`"`+declared[1]+id+`"`), 1)
		}
	}
	return raw
}
