// Package healthidentity defines the shared exact report receipt identity.
package healthidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ReportIdentityHeader opts a guarded caller into the exact report receipt identity.
const ReportIdentityHeader = "X-FC-Health-Report-Identity"

// Report returns the bounded project partition and report key. The version,
// fixed-width digests and explicitly framed tuple never depend on display text.
func Report(project, worker, kind, reference string) (string, string) {
	projectFrame, _ := json.Marshal([2]string{"health-report-project/v1", project})
	projectHash := sha256.Sum256(projectFrame)
	partition := "h1:" + hex.EncodeToString(projectHash[:])
	reportFrame, _ := json.Marshal([5]string{"health-report/v1", project, worker, kind, reference})
	reportHash := sha256.Sum256(reportFrame)
	return partition, partition + ":" + hex.EncodeToString(reportHash[:])
}
