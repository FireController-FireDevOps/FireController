//go:build race

package core

import "time"

// WithRaceFixtureForegroundWorkTimeout adjusts only the admitted transaction's
// work deadline for an explicitly opened race-test fixture. The normal
// admission, background, and other stores' budgets are unchanged. This option
// is not present in a non-race build.
func WithRaceFixtureForegroundWorkTimeout(timeout time.Duration) OpenOption {
	return func(options *storeOptions) error {
		if timeout < writeTimeout || timeout > 5*writeTimeout {
			return Fail("configuration_invalid", "The race fixture work timeout is out of bounds.", 500)
		}
		options.foregroundWorkTimeout = timeout
		return nil
	}
}
