package settingsmodel

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FullCISet is one more workflow, label and status for full CI on review
// close, beside the one the three FullCI settings name.
type FullCISet struct {
	Workflow string `json:"workflow"`
	Label    string `json:"label"`
	Status   string `json:"status"`
}

var errFullCISets = errors.New("settings.review.full_ci_more must be a JSON list of {workflow,label,status} with distinct labels and statuses")

// ParseFullCISets reads settings.review.full_ci_more; empty means none.
func ParseFullCISets(value string) ([]FullCISet, error) {
	if value == "" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(value)))
	dec.DisallowUnknownFields()
	var sets []FullCISet
	if dec.Decode(&sets) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || len(sets) == 0 {
		return nil, errFullCISets
	}
	labels, statuses := map[string]bool{}, map[string]bool{}
	for _, s := range sets {
		if !workflowFile.MatchString(s.Workflow) || !validFullCIName(s.Label) || !validFullCIName(s.Status) {
			return nil, errFullCISets
		}
		label, status := fullCINameKey(s.Label), fullCINameKey(s.Status)
		if labels[label] || statuses[status] {
			return nil, errFullCISets
		}
		labels[label], statuses[status] = true, true
	}
	return sets, nil
}

func validFullCIName(value string) bool {
	return value != "" && len(value) <= 100 && strings.TrimSpace(value) == value &&
		utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

// GitHub matches label names and commit-status contexts without regard to
// case. Use the smallest rune in each Unicode simple-fold cycle as a map
// key (strings.EqualFold equivalence) without changing the configured name.
func fullCINameKey(value string) string {
	return strings.Map(func(r rune) rune {
		key := r
		for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
			if folded < key {
				key = folded
			}
		}
		return key
	}, value)
}
