// Package clientbundlemodel describes the client bundles a service offers to
// the machines that use it. The service and its clients share these rules.
package clientbundlemodel

import (
	"errors"
	"regexp"
)

// MaxArchiveBytes bounds one compressed platform bundle.
const MaxArchiveBytes = 128 << 20

var (
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	platformPattern = regexp.MustCompile(`^(linux|darwin|windows)-(amd64|arm64)$`)
)

// Bundle is one platform's archive, named by its content.
type Bundle struct {
	Platform string `json:"platform"`
	SHA256   string `json:"sha256"`
	Bytes    int64  `json:"bytes"`
}

// Manifest lists the bundles built from the same source as the service. An
// empty source revision with no bundles means the service carries none.
type Manifest struct {
	SourceRevision string   `json:"source_revision"`
	Bundles        []Bundle `json:"bundles"`
}

func ValidRevision(value string) bool { return revisionPattern.MatchString(value) }
func ValidDigest(value string) bool   { return digestPattern.MatchString(value) }
func ValidPlatform(value string) bool { return platformPattern.MatchString(value) }

// Validate checks shape and bounds, not content.
func (m Manifest) Validate() error {
	invalid := errors.New("invalid client bundle manifest")
	if m.SourceRevision == "" && len(m.Bundles) == 0 {
		return nil
	}
	if !ValidRevision(m.SourceRevision) || len(m.Bundles) == 0 {
		return invalid
	}
	seen := map[string]bool{}
	for _, b := range m.Bundles {
		if !ValidPlatform(b.Platform) || seen[b.Platform] || !ValidDigest(b.SHA256) || b.Bytes < 1 || b.Bytes > MaxArchiveBytes {
			return invalid
		}
		seen[b.Platform] = true
	}
	return nil
}

// For returns the bundle for one platform.
func (m Manifest) For(platform string) (Bundle, bool) {
	for _, b := range m.Bundles {
		if b.Platform == platform {
			return b, true
		}
	}
	return Bundle{}, false
}
