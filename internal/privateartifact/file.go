// Package privateartifact provides local artifacts whose privacy is set before
// any content is written.
package privateartifact

import "errors"

var ErrACLUnsupported = errors.New("export volume does not enforce file ACLs")
