//go:build !linux

package mcpadapter

import "os"

// A platform without a verified independent pipe reopen must not mutate the
// inherited file description. Existing deadline-capable stdout still works.
func reopenProgressPipe(_ *os.File) *os.File { return nil }

func socketProgressSender(_ *os.File) func([]byte) (int, error) { return nil }
