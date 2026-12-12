// Package settingsmodel defines the public descriptors for typed operator settings.
package settingsmodel

import (
	"slices"
	"strconv"
	"strings"
)

const (
	Prefix      = "settings."
	AutoRestack = Prefix + "review.auto_restack"
	On          = "on"
	Off         = "off"

	RoutineWakeIntervalPrefix = Prefix + "wake.routine_interval_seconds."
	RoutineWakeDefaultSeconds = 900
	RoutineWakeMaxSeconds     = 24 * 60 * 60

	// The separator was never valid in an opaque variable key. Legacy
	// variables with a settings. prefix therefore cannot become settings.
	storagePrefix = Prefix + ":"
)

type Descriptor struct {
	Key             string   `json:"key"`
	Description     string   `json:"description"`
	Default         string   `json:"default"`
	Values          []string `json:"values"`
	Scopes          []string `json:"scopes"`
	Effect          string   `json:"effect"`
	InstanceOffVeto bool     `json:"instance_off_veto"`
	WorkerID        string   `json:"worker_id,omitempty"`
	MaxSeconds      int      `json:"max_seconds,omitempty"`
}

func Lookup(key string) (Descriptor, bool) {
	if key == AutoRestack {
		return Descriptor{
			Key: AutoRestack, Description: "Automatically restack stacked review PRs.",
			Default: Off, Values: []string{On, Off}, Scopes: []string{"instance", "project"},
			Effect: "live", InstanceOffVeto: true,
		}, true
	}
	worker, found := strings.CutPrefix(key, RoutineWakeIntervalPrefix)
	id, validPrefix := strings.CutPrefix(worker, "worker_")
	if found && validPrefix && len(id) == 32 && strings.Trim(id, "0123456789abcdef") == "" {
		return Descriptor{
			Key: key, Description: "Minimum seconds between automatic routine wakes for this worker (0 disables the minimum).",
			Default: strconv.Itoa(RoutineWakeDefaultSeconds), Values: []string{}, Scopes: []string{"project"},
			Effect: "live", WorkerID: worker, MaxSeconds: RoutineWakeMaxSeconds,
		}, true
	}
	return Descriptor{}, false
}

func (d Descriptor) ValidValue(value string) bool {
	if d.MaxSeconds > 0 {
		seconds, err := strconv.Atoi(value)
		return err == nil && seconds >= 0 && seconds <= d.MaxSeconds && strconv.Itoa(seconds) == value
	}
	return slices.Contains(d.Values, value)
}
func (d Descriptor) ValidScope(scope string) bool { return slices.Contains(d.Scopes, scope) }

func (d Descriptor) StorageKey() string { return storagePrefix + strings.TrimPrefix(d.Key, Prefix) }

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
