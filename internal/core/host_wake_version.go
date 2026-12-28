package core

import "net/http"

// HostWakeJobIDs opts into job identity only on the already authorized host
// attention projection. Older consumers with strict decoders see no new fields.
func HostWakeJobIDs(header http.Header) bool {
	values := header.Values("X-FC-Host-Wake-Job-IDs")
	return len(values) == 1 && values[0] == "1"
}
