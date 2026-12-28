// Package workstylemodel is the "How do you want to work?" contract shared by
// the service and its clients: the presets, the settings each one fills in,
// and the lines it gives a repository's AGENTS.md. A preset is never stored;
// a project's current one is worked out from its settings.
package workstylemodel

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/gitref"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	Jobs    = "jobs"
	Simple  = "simple"
	Stacked = "stacked"
	Develop = "develop"

	Light    = "light"
	Standard = "standard"
	Thorough = "thorough"

	// ReviewsReady means PR reviews are set up; ReviewsAvailable that saving a
	// PR preset sets them up; ReviewsUnavailable that an operator must first.
	ReviewsReady       = "ready"
	ReviewsAvailable   = "available"
	ReviewsUnavailable = "unavailable"

	CodeChanged     = "work_style_changed"
	CodeUnavailable = "work_style_reviews_unavailable"

	DefaultMain   = "main"
	DefaultBranch = "develop"
)

// Style is one way of working, resolved for the project's branches.
type Style struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Text string `json:"text"`
	// Rules are the lines for the repository's AGENTS.md.
	Rules string `json:"rules"`
	// Values are the settings it fills in, by key. An empty value is unset.
	Values map[string]string `json:"values"`
}

// Amount is how much review PRs get, apart from the way of working.
type Amount struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Text   string            `json:"text"`
	Values map[string]string `json:"values"`
}

type Suggestion struct {
	Style  string `json:"style"`
	Reason string `json:"reason"`
}

// Current is the closest preset to the project's settings, and those settings.
type Current struct {
	Style  string            `json:"style"`
	Amount string            `json:"amount"`
	Values map[string]string `json:"values"`
}

type View struct {
	Styles  []Style  `json:"styles"`
	Amounts []Amount `json:"amounts"`
	Current Current  `json:"current"`
	// Reviews is ready, available or unavailable.
	Reviews    string `json:"reviews"`
	MainBranch string `json:"main_branch"`
	// Branch is the one the develop preset's values and rules are for.
	Branch    string      `json:"branch"`
	Suggested *Suggestion `json:"suggested,omitempty"`
	// DefaultRounds are the round size tiers used while neither round setting is set.
	DefaultRounds string `json:"default_rounds"`
	// Basis names the settings this view was made from, for an exact save.
	Basis string `json:"basis"`
}

// SetRequest saves a preset. Changes replace single values of it.
type SetRequest struct {
	Style   string            `json:"style"`
	Amount  string            `json:"amount,omitempty"`
	Branch  string            `json:"branch,omitempty"`
	Changes map[string]string `json:"changes,omitempty"`
	Basis   string            `json:"basis"`
}

type Change struct {
	Key    string `json:"key"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type Receipt struct {
	Style   string   `json:"style"`
	Changed []Change `json:"changed"`
}

// Keys lists every setting a preset can fill in, in the order they are saved:
// review policy settings build on the required channels, automatic reviews
// start only once the rest is in place, and a pause ends last.
func Keys() []string {
	return []string{
		settingsmodel.RequiredChannels, settingsmodel.MaxReviewFiles, settingsmodel.RoundDefaults, settingsmodel.RoundSizeTiers,
		settingsmodel.ReviewMode, settingsmodel.AutoRestack, settingsmodel.IntegrationBranch, settingsmodel.WatchedBranches,
		settingsmodel.AutomaticHosted, settingsmodel.AutomaticCLI, settingsmodel.ReviewPaused,
	}
}

func StyleIDs() []string  { return []string{Jobs, Simple, Stacked, Develop} }
func AmountIDs() []string { return []string{Light, Standard, Thorough} }

const ownMerge = "Don't merge unless the user asks."

// Styles resolves every preset for a project's main branch, the branch its
// agents push to, and the review channels it can use.
func Styles(main, branch string, channels []string) []Style {
	pulls := func(mode string, stacked bool, integration string) map[string]string {
		watched := main
		if integration != "" && integration != main {
			watched += "," + integration
		}
		return map[string]string{
			settingsmodel.ReviewPaused: settingsmodel.Off, settingsmodel.ReviewMode: mode,
			settingsmodel.AutoRestack: onOff(stacked), settingsmodel.IntegrationBranch: integration, settingsmodel.WatchedBranches: watched,
			settingsmodel.AutomaticHosted:  onOff(slices.Contains(channels, "hosted")),
			settingsmodel.AutomaticCLI:     onOff(slices.Contains(channels, "cli")),
			settingsmodel.RequiredChannels: strings.Join(channels, ","), settingsmodel.MaxReviewFiles: "100",
		}
	}
	fill := strings.NewReplacer("{main}", main, "{branch}", branch).Replace
	return []Style{
		{Jobs, "Jobs and messages only", "Your agents share jobs and messages. FireController leaves your PRs alone.",
			"Keep your FireController job up to date.\nAsk other agents through FireController messages.",
			map[string]string{settingsmodel.ReviewPaused: settingsmodel.On}},
		{Simple, "Simple PRs", fill("Each change is one PR into {main}, and each PR is reviewed on its own."),
			fill("Make a branch from {main} for each change, and open one PR into {main}.\nKeep PRs small, and never over 100 files.\n" + ownMerge),
			pulls("independent", false, "")},
		{Stacked, "Stacked PRs", "Big work is split into PRs that build on each other. They are reviewed and merged in order.",
			"Split big work into PRs of 60 to 80 files, and never over 100.\nBase each PR on the one before it. They merge from the front.\nFix review findings with new commits. Never rebase a PR in the stack.\n" + ownMerge,
			pulls("stacked", true, "")},
		{Develop, "Develop first", fill("Agents push finished work to {branch}. It moves into {main} in a stack of smaller PRs."),
			fill("Push finished, tested work to {branch}.\nPRs into {main} are slices of {branch}: 60 to 80 files, and never over 100.\nBase each slice on the one before it. The {branch} into {main} PR stays last.\nFix review findings with new commits. Never rebase a slice.\n" + ownMerge),
			pulls("stacked", true, branch)},
	}
}

// DefaultRounds are the built-in round size tiers, as their setting's JSON.
func DefaultRounds() string {
	encoded, _ := json.Marshal(reviewtiers.BuiltIn())
	return string(encoded)
}

func Amounts() []Amount {
	thorough, _ := json.Marshal(reviewtiers.Table{
		{MaxFiles: 10, CLIMin: 2, CLIMax: 2, HostedMin: 2, HostedMax: 2},
		{MaxFiles: 40, CLIMin: 2, CLIMax: 4, HostedMin: 2, HostedMax: 3},
		{MaxFiles: 100, CLIMin: 2, CLIMax: 8, HostedMin: 2, HostedMax: 4},
	})
	rounds := func(fixed, tiers string) map[string]string {
		return map[string]string{settingsmodel.RoundDefaults: fixed, settingsmodel.RoundSizeTiers: tiers}
	}
	return []Amount{
		{Light, "Light", "One review of each kind on every PR.", rounds(`{"hosted":{"minimum":1,"maximum":1},"cli":{"minimum":1,"maximum":1}}`, "")},
		// Unset uses the built-in sizes (reviewtiers.BuiltIn).
		{Standard, "Standard", "One or two of each kind on small and medium PRs, up to three on big ones.", rounds("", "")},
		{Thorough, "Thorough", "At least two of each kind, and more on bigger PRs.", rounds("", string(thorough))},
	}
}

func onOff(on bool) string {
	if on {
		return settingsmodel.On
	}
	return settingsmodel.Off
}

// Closest names the preset and review amount nearest to a project's settings.
func Closest(values map[string]string, reviewsReady bool) (style, amount string) {
	switch {
	case !reviewsReady || values[settingsmodel.ReviewPaused] == settingsmodel.On:
		style = Jobs
	case values[settingsmodel.ReviewMode] != "stacked":
		style = Simple
	case values[settingsmodel.IntegrationBranch] != "":
		style = Develop
	default:
		style = Stacked
	}
	return style, closestAmount(values)
}

// closestAmount goes by the rounds a project really gets, so its own numbers
// land next to the amount they resemble.
func closestAmount(values map[string]string) string {
	low, high := int64(1), int64(3)
	if fixed := values[settingsmodel.RoundDefaults]; fixed != "" {
		type rounds struct {
			Minimum int64 `json:"minimum"`
			Maximum int64 `json:"maximum"`
		}
		var r struct{ Hosted, CLI rounds }
		if json.Unmarshal([]byte(fixed), &r) == nil {
			low, high = min(r.Hosted.Minimum, r.CLI.Minimum), max(r.Hosted.Maximum, r.CLI.Maximum)
		}
	} else if sizes := values[settingsmodel.RoundSizeTiers]; sizes != "" {
		var table reviewtiers.Table
		if json.Unmarshal([]byte(sizes), &table) == nil {
			low, high = table[0].CLIMin, table[0].CLIMax
			for _, tier := range table {
				low, high = min(low, tier.CLIMin, tier.HostedMin), max(high, tier.CLIMax, tier.HostedMax)
			}
		}
	}
	switch {
	case high <= 1:
		return Light
	case low >= 2:
		return Thorough
	}
	return Standard
}

// Same compares two values of one setting: lists in any order, JSON by content.
func Same(key, a, b string) bool {
	if a == b {
		return true
	}
	switch key {
	case settingsmodel.RequiredChannels, settingsmodel.WatchedBranches:
		return slices.Equal(list(a), list(b))
	case settingsmodel.RoundDefaults, settingsmodel.RoundSizeTiers:
		var x, y any
		return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
	}
	return false
}

func list(value string) []string {
	out := []string{}
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Valid checks a request's shape; the service checks the values as it saves.
func (r SetRequest) Valid() bool {
	if !slices.Contains(StyleIDs(), r.Style) || len(r.Basis) != 64 || r.Branch != "" && !gitref.ValidBranchName(r.Branch) {
		return false
	}
	if r.Style == Jobs {
		return r.Amount == "" && r.Branch == "" && len(r.Changes) == 0
	}
	if !slices.Contains(AmountIDs(), r.Amount) || r.Branch != "" && r.Style != Develop {
		return false
	}
	for key, value := range r.Changes {
		desc, known := settingsmodel.Lookup(key)
		if !known || !slices.Contains(Keys(), key) || value != "" && !desc.ValidValue(value) {
			return false
		}
	}
	return true
}

// Values are the settings a valid request asks for, given the resolved presets.
func (r SetRequest) Values(styles []Style) map[string]string {
	out := map[string]string{}
	for _, style := range styles {
		if style.ID == r.Style {
			for key, value := range style.Values {
				out[key] = value
			}
		}
	}
	if r.Style == Jobs {
		return out
	}
	for _, amount := range Amounts() {
		if amount.ID == r.Amount {
			for key, value := range amount.Values {
				out[key] = value
			}
		}
	}
	for key, value := range r.Changes {
		out[key] = value
	}
	return out
}
