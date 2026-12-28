//go:build !linux && !darwin

package clientupdate

// Managed release selection requires the Linux or macOS exchange and lock implementation.
const supported = false

func (i Installation) lock() (func(), bool, error)           { return nil, false, ErrUnsupported }
func (i Installation) lockFile(string) (func(), bool, error) { return nil, false, ErrUnsupported }
