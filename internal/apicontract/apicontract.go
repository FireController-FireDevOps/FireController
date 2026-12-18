// Package apicontract holds field rules the Go service and the browser share.
//
// webapp/src/api-contract.json lists valid and invalid examples for each rule.
// This package and webapp/src/api.ts are both tested against that file, so a
// value the service writes is one the browser reads. Add a rule here and in the
// file together when a field is validated on both sides.
package apicontract

import (
	"regexp"
	"time"
)

// MaxPullNumber is the largest pull request number either side accepts.
const MaxPullNumber = 2147483647

var timestampShape = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$`)

// Timestamp reports whether value is a canonical RFC 3339 time: two-digit
// fields, a period before fractional seconds, an upper-case T and Z, and a
// real calendar date. time.Parse alone also accepts a one-digit hour and a
// comma, which the browser refuses.
func Timestamp(value string) bool {
	if len(value) > 64 || !timestampShape.MatchString(value) {
		return false
	}
	// The browser refuses offsets past 23:59, which time.Parse accepts.
	if zone := value[len(value)-6:]; zone[0] == '+' || zone[0] == '-' {
		if zone[1:3] > "23" || zone[4:6] > "59" {
			return false
		}
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

// PullNumber reports whether n is a pull request number both sides accept.
func PullNumber(n float64) bool {
	return n >= 1 && n <= MaxPullNumber && n == float64(int64(n))
}
