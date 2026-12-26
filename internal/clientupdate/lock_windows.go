package clientupdate

// Selecting a release relies on replacing a symbolic link in one step, which
// Windows does not offer.
const supported = false

func (i Installation) lock() (func(), bool, error)           { return nil, false, ErrUnsupported }
func (i Installation) lockFile(string) (func(), bool, error) { return nil, false, ErrUnsupported }
func syncDisk()                                              {}
