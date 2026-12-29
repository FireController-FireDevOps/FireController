package settingsmodel

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// AutoEnrollRound is the review rounds one channel gets when a PR is added:
// closed, or a grant of maximum rounds of which minimum are required.
type AutoEnrollRound struct {
	Minimum *int64 `json:"minimum,omitempty"`
	Maximum *int64 `json:"maximum,omitempty"`
	Closed  bool   `json:"closed,omitempty"`
}

// AutoEnrollRule adds open PRs opened by one GitHub account. Login is shown
// to people only; matching uses AuthorID, GitHub's stable account id.
type AutoEnrollRule struct {
	AuthorID int64                      `json:"author_id"`
	Login    string                     `json:"login,omitempty"`
	Rounds   map[string]AutoEnrollRound `json:"rounds"`
}

// MaxAutoEnrollRules bounds the rules of one project.
const MaxAutoEnrollRules = 16

var errAutoEnroll = errors.New("auto-enroll rules must be a JSON list of {author_id, login, rounds} with distinct positive author ids and rounds for cli and/or hosted")

// ParseAutoEnrollRules validates the setting's JSON. Empty means no rules.
func ParseAutoEnrollRules(value string) ([]AutoEnrollRule, error) {
	if value == "" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(value)))
	dec.DisallowUnknownFields()
	var rules []AutoEnrollRule
	if dec.Decode(&rules) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || len(rules) == 0 || len(rules) > MaxAutoEnrollRules {
		return nil, errAutoEnroll
	}
	seen := map[int64]bool{}
	for _, rule := range rules {
		if rule.AuthorID <= 0 || seen[rule.AuthorID] || len(rule.Login) > 100 ||
			!utf8.ValidString(rule.Login) || strings.ContainsFunc(rule.Login, unicode.IsControl) || len(rule.Rounds) == 0 {
			return nil, errAutoEnroll
		}
		seen[rule.AuthorID] = true
		for channel, round := range rule.Rounds {
			if !slices.Contains([]string{"cli", "hosted"}, channel) || !validAutoEnrollRound(round) {
				return nil, errAutoEnroll
			}
		}
	}
	return rules, nil
}

func validAutoEnrollRound(r AutoEnrollRound) bool {
	if r.Closed {
		return r.Minimum == nil && r.Maximum == nil
	}
	if r.Maximum == nil || *r.Maximum < 1 || *r.Maximum > 1000 {
		return false
	}
	return r.Minimum == nil || *r.Minimum >= 0 && *r.Minimum <= *r.Maximum
}

// Rule returns the rule for a PR author, if any.
func AutoEnrollRuleFor(rules []AutoEnrollRule, author int64) (AutoEnrollRule, bool) {
	for _, rule := range rules {
		if author > 0 && rule.AuthorID == author {
			return rule, true
		}
	}
	return AutoEnrollRule{}, false
}
