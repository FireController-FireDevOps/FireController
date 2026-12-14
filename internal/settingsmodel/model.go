// Package settingsmodel defines the public descriptors for typed operator settings.
package settingsmodel

import (
	"slices"
	"strconv"
	"strings"
)

const (
	Prefix         = "settings."
	AutoRestack    = Prefix + "review.auto_restack"
	HostedDispatch = Prefix + "review.hosted_dispatch"
	CLIDispatch    = Prefix + "review.cli_dispatch"
	On             = "on"
	Off            = "off"
	Hold           = "hold"
	Quiet          = "quiet"
	ContactFeed    = Prefix + "contact.feed"

	JobQuietTimeout      = Prefix + "jobs.quiet_timeout_seconds"
	WorkerLaunchDeadline = Prefix + "workers.launch_deadline_seconds"

	RoutineWakeIntervalPrefix = Prefix + "wake.routine_interval_seconds."
	RoutineWakeDefaultSeconds = 900
	RoutineWakeMaxSeconds     = 24 * 60 * 60

	// The separator was never valid in an opaque variable key. Legacy
	// variables with a settings. prefix therefore cannot become settings.
	storagePrefix = Prefix + ":"
)

type Descriptor struct {
	Key               string            `json:"key"`
	Type              string            `json:"type"`
	ReadAuthority     string            `json:"read_authority"`
	WriteAuthority    map[string]string `json:"write_authority"`
	Description       string            `json:"description"`
	Default           string            `json:"default"`
	Values            []string          `json:"values"`
	Scopes            []string          `json:"scopes"`
	Effect            string            `json:"effect"`
	EffectBoundary    string            `json:"effect_boundary"`
	InstanceOffVeto   bool              `json:"instance_off_veto"`
	InstanceVetoValue string            `json:"instance_veto_value,omitempty"`
	RestartRequired   bool              `json:"restart_required"`
	WorkerID          string            `json:"worker_id,omitempty"`
	MaxSeconds        int               `json:"max_seconds,omitempty"`
}

type reviewDescriptor struct {
	key, description, effectBoundary, defaultValue, stopValue string
}

var reviewDescriptors = [...]reviewDescriptor{
	{AutoRestack, "Automatically restack stacked review PRs.", "before_automatic_branch_push", Off, Off},
	{CLIDispatch, "Admit new CLI provider processes.", "before_cli_process_launch", On, Hold},
	{HostedDispatch, "Admit new Hosted allowance queries and review posts.", "before_hosted_allowance_query_or_review_post", On, Hold},
}

// ReviewSettings lists the shared review descriptors.
func ReviewSettings() []Descriptor {
	out := make([]Descriptor, 0, len(reviewDescriptors))
	for _, setting := range reviewDescriptors {
		out = append(out, setting.descriptor())
	}
	return out
}

// Settings lists the finite registry. Worker-specific settings are looked up by key.
func Settings() []Descriptor {
	out := ReviewSettings()
	for _, key := range []string{JobQuietTimeout, WorkerLaunchDeadline, ContactFeed} {
		setting, _ := Lookup(key)
		out = append(out, setting)
	}
	return out
}

func (setting reviewDescriptor) descriptor() Descriptor {
	return Descriptor{
		Key: setting.key, Description: setting.description, Type: "enum", Default: setting.defaultValue,
		Values: []string{On, setting.stopValue}, Scopes: []string{"instance", "project"},
		ReadAuthority: "project_read", WriteAuthority: map[string]string{"instance": "instance_admin", "project": "project_admin"},
		Effect: "live", EffectBoundary: setting.effectBoundary,
		InstanceOffVeto: setting.stopValue == Off, InstanceVetoValue: setting.stopValue,
	}
}

func contactFeedSetting() Descriptor {
	return Descriptor{
		Key: ContactFeed, Description: "Send watched branch CI failures and verified queued PR merges to the project contact. Quiet delivers to the inbox without a wake.",
		Type: "enum", Default: Off, Values: []string{Off, On, Quiet}, Scopes: []string{"project"},
		ReadAuthority: "project_read", WriteAuthority: map[string]string{"project": "project_admin"},
		Effect: "live", EffectBoundary: "before_contact_notice_publication",
	}
}

func Lookup(key string) (Descriptor, bool) {
	if key == ContactFeed {
		return contactFeedSetting(), true
	}
	for _, setting := range reviewDescriptors {
		if setting.key == key {
			return setting.descriptor(), true
		}
	}
	var description, defaultValue, boundary string
	switch key {
	case JobQuietTimeout:
		description, defaultValue, boundary = "Seconds before an active job without a blocker is quiet.", "7200", "before_quiet_work_check"
	case WorkerLaunchDeadline:
		description, defaultValue, boundary = "Seconds for a spawned worker to claim its wake and send its startup receipt.", "600", "before_worker_launch_queued"
	}
	if defaultValue != "" {
		return Descriptor{
			Key: key, Type: "integer", Description: description, Default: defaultValue, Values: []string{},
			Scopes: []string{"instance", "project"}, ReadAuthority: "project_read",
			WriteAuthority: map[string]string{"instance": "instance_admin", "project": "project_admin"},
			Effect:         "live", EffectBoundary: boundary, MaxSeconds: 30 * 24 * 60 * 60,
		}, true
	}
	worker, found := strings.CutPrefix(key, RoutineWakeIntervalPrefix)
	id, validPrefix := strings.CutPrefix(worker, "worker_")
	if found && validPrefix && len(id) == 32 && strings.Trim(id, "0123456789abcdef") == "" {
		return Descriptor{
			Key: key, Description: "Minimum seconds between automatic routine wakes for this worker (0 disables the minimum).",
			Type: "integer", ReadAuthority: "project_read", WriteAuthority: map[string]string{"project": "project_admin"},
			Default: strconv.Itoa(RoutineWakeDefaultSeconds), Values: []string{}, Scopes: []string{"project"},
			Effect: "live", EffectBoundary: "before_automatic_routine_wake", WorkerID: worker, MaxSeconds: RoutineWakeMaxSeconds,
		}, true
	}
	return Descriptor{}, false
}

func (d Descriptor) ValidValue(value string) bool {
	if d.MaxSeconds > 0 {
		seconds, err := strconv.Atoi(value)
		return err == nil && (seconds > 0 || seconds == 0 && d.WorkerID != "") && seconds <= d.MaxSeconds && strconv.Itoa(seconds) == value
	}
	return slices.Contains(d.Values, value)
}
func (d Descriptor) ValidScope(scope string) bool { return slices.Contains(d.Scopes, scope) }

func (d Descriptor) StorageKey() string { return storagePrefix + strings.TrimPrefix(d.Key, Prefix) }

func RoutineWakeStoragePrefix() string {
	return storagePrefix + strings.TrimPrefix(RoutineWakeIntervalPrefix, Prefix)
}

func StoredDescriptor(key string) (Descriptor, bool) {
	suffix, found := strings.CutPrefix(key, storagePrefix)
	if !found {
		return Descriptor{}, false
	}
	return Lookup(Prefix + suffix)
}

type ScopeValue struct {
	Value    string `json:"value,omitempty"`
	Revision int64  `json:"revision"`
}

type Detail struct {
	Descriptor Descriptor `json:"descriptor"`
	Value      string     `json:"value"`
	Scope      string     `json:"scope"`
	Vetoed     bool       `json:"vetoed"`
	Instance   ScopeValue `json:"instance"`
	Project    ScopeValue `json:"project"`
}

type SetRequest struct {
	Scope            string `json:"scope"`
	Value            string `json:"value"`
	ExpectedRevision *int64 `json:"expected_revision"`
}

type Catalog struct {
	Settings []Descriptor `json:"settings"`
}

type ResetRequest struct {
	Scope            string `json:"scope"`
	ExpectedRevision *int64 `json:"expected_revision"`
}
