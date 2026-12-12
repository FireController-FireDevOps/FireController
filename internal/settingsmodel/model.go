// Package settingsmodel defines the public descriptors for typed operator settings.
package settingsmodel

import (
	"slices"
	"strings"
)

const (
	Prefix      = "settings."
	AutoRestack = Prefix + "review.auto_restack"
	On          = "on"
	Off         = "off"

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
}

func Lookup(key string) (Descriptor, bool) {
	switch key {
	case AutoRestack:
		return Descriptor{
			Key: AutoRestack, Description: "Automatically restack stacked review PRs.",
			Default: Off, Values: []string{On, Off}, Scopes: []string{"instance", "project"},
			Effect: "live", InstanceOffVeto: true,
		}, true
	default:
		return Descriptor{}, false
	}
}

func (d Descriptor) ValidValue(value string) bool { return slices.Contains(d.Values, value) }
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
