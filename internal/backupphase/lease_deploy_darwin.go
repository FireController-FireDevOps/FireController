package backupphase

import "os"

// The host deploy request protocol uses Linux OFD locks. On macOS F_GETLK
// also reports flock locks, so probing the phase lease would interpret the
// backup's own storage lock as a deploy request.
func deployRequested(*os.File) (bool, error) { return false, nil }
