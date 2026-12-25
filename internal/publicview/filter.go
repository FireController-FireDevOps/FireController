package publicview

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

var errShape = errors.New("the answer doesn't match its public shape")

type object = map[string]any

func decodeObject(data []byte) (object, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var out object
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// filter rebuilds answers from the fields table, so nothing gets through
// unless the table names it.
type filter struct {
	store *core.Store
	slug  string
}

func (f filter) object(in object, shape string) (object, error) {
	rules, ok := fields[shape]
	if !ok {
		return nil, errShape
	}
	out := object{}
	for name, rule := range rules {
		value, exists := in[name]
		if !exists || rule == omit {
			continue
		}
		switch rule {
		case show:
			if !plain(value) {
				return nil, errShape
			}
			out[name] = value
		case blank:
			out[name] = empty(value)
		case slug:
			out[name] = f.slug
		case alias:
			text, ok := value.(string)
			if !ok {
				return nil, errShape
			}
			out[name] = f.alias(text)
		case page:
			text, ok := value.(string)
			if !ok {
				return nil, errShape
			}
			if text != "" {
				sealed, err := f.store.SealVisitorCursor(text)
				if err != nil {
					return nil, err
				}
				text = sealed
			}
			out[name] = text
		default:
			inner, ok := shapeName(rule)
			if !ok {
				return nil, errShape
			}
			nested, err := f.value(value, inner)
			if err != nil {
				return nil, err
			}
			out[name] = nested
		}
	}
	return out, nil
}

func (f filter) value(value any, shape string) (any, error) {
	switch value := value.(type) {
	case nil:
		return nil, nil
	case object:
		return f.object(value, shape)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			item, ok := item.(object)
			if !ok {
				return nil, errShape
			}
			filtered, err := f.object(item, shape)
			if err != nil {
				return nil, err
			}
			out[i] = filtered
		}
		return out, nil
	}
	return nil, errShape
}

// list filters a plain page of items, which has no shape of its own.
func (f filter) list(in object, item string) (object, error) {
	items, err := f.value(in["items"], item)
	if err != nil {
		return nil, err
	}
	out := object{"items": items}
	more, _ := in["has_more"].(bool)
	out["has_more"] = more
	if cursor := text(in, "cursor"); cursor != "" {
		if out["cursor"], err = f.store.SealVisitorCursor(cursor); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// alias keeps the kind of the identifier, such as job_, because pages check it.
func (f filter) alias(id string) string {
	if id == "" {
		return ""
	}
	kind, position := id, ""
	if i := strings.LastIndex(id, ":finding:"); i >= 0 {
		if number, err := strconv.ParseUint(id[i+len(":finding:"):], 10, 32); err == nil {
			kind, position = id[:i], ":finding:"+strconv.FormatUint(number, 10)
		}
	}
	return knownKind.FindString(kind) + f.store.VisitorAlias(kind) + position
}

var knownKind = regexp.MustCompile(`^(?:job|review_attempt|review_evidence)_`)

// plain refuses an object under "show": its fields need their own rules.
func plain(value any) bool {
	switch value := value.(type) {
	case object:
		return false
	case []any:
		return !slices.ContainsFunc(value, func(item any) bool { return !plain(item) })
	}
	return true
}

func empty(value any) any {
	switch value.(type) {
	case nil:
		return nil
	case string:
		return ""
	case json.Number:
		return 0
	case bool:
		return false
	case []any:
		return []any{}
	}
	return object{}
}

func list(in object, name string) []object {
	items, _ := in[name].([]any)
	out := make([]object, 0, len(items))
	for _, item := range items {
		if item, ok := item.(object); ok {
			out = append(out, item)
		}
	}
	return out
}

// keep drops the items of a list that a visitor may not see at all.
func keep(in object, name string, wanted func(object) bool) {
	kept := []any{}
	for _, item := range list(in, name) {
		if wanted(item) {
			kept = append(kept, item)
		}
	}
	in[name] = kept
}

func text(in object, name string) string {
	value, _ := in[name].(string)
	return value
}
