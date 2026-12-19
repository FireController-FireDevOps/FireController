package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

func TestNamedCIWatchOnlyCanonicalOlderPauseEpochReleasesASlot(t *testing.T) {
	identity := cimodel.NamedWatchIdentity{Repository: "owner/repo", RepositoryID: 801, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
		MergeSHA: strings.Repeat("d", 40), BaseRef: "develop", GateRef: "main", PullNumber: 42, WorkflowID: 10, RunID: 11, Attempt: 1, JobID: 12,
		JobName: "Lint", CheckName: "lint", CheckRunID: 13, CheckSuiteID: 14, CheckAppID: 15, AccountID: 16}
	if !identity.Valid() {
		t.Fatal("fixture identity invalid")
	}
	pin := NamedCIWatchReaderPin{Capability: "cap", Fingerprint: strings.Repeat("c", 64), Revision: 1, Account: 16}
	row := func(revision int64, pin NamedCIWatchReaderPin) string {
		data, err := json.Marshal(registeredNamedCIWatchIdentity{identity, &pin, &revision})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	old := row(1, pin)
	if !namedCIWatchPastPauseEpoch(old, 2) {
		t.Fatal("canonical row from an earlier pause epoch kept its slot")
	}
	otherAccount := pin
	otherAccount.Account = 17
	for name, raw := range map[string]string{
		"same epoch":         old,
		"noncanonical":       old + " ",
		"no identity":        `{"enrollment_pause_revision":0}`,
		"no epoch":           strings.Replace(old, `,"enrollment_pause_revision":1`, "", 1),
		"mismatched account": row(1, otherAccount),
	} {
		revision := int64(2)
		if name == "same epoch" {
			revision = 1
		}
		if namedCIWatchPastPauseEpoch(raw, revision) {
			t.Fatalf("%s released a slot", name)
		}
	}
}
