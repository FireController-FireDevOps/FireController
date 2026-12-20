package cimodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNamedWatchIdentityRetainedContract(t *testing.T) {
	raw := `{"Repository":"owner/repo","HeadSHA":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","BaseSHA":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","MergeSHA":"cccccccccccccccccccccccccccccccccccccccc","BaseRef":"develop","GateRef":"main","JobName":"build","CheckName":"CI / build","RepositoryID":1,"PullNumber":2,"WorkflowID":3,"RunID":4,"Attempt":5,"JobID":6,"CheckRunID":7,"CheckSuiteID":8,"CheckAppID":9,"AccountID":10}`
	var exact NamedWatchIdentity
	if err := json.Unmarshal([]byte(raw), &exact); err != nil || !exact.Valid() {
		t.Fatalf("retained identity rejected: %v", err)
	}
	roundTrip, err := json.Marshal(exact)
	if err != nil || string(roundTrip) != raw {
		t.Fatalf("retained format changed: %v %s", err, roundTrip)
	}
	for _, mutate := range []func(*NamedWatchIdentity){
		func(i *NamedWatchIdentity) { i.Attempt = 0 },
		func(i *NamedWatchIdentity) { i.AccountID = -1 },
		func(i *NamedWatchIdentity) { i.MergeSHA = i.BaseSHA },
		func(i *NamedWatchIdentity) { i.HeadSHA = strings.ToUpper(i.HeadSHA) },
		func(i *NamedWatchIdentity) { i.BaseSHA = strings.Repeat("0", 40) },
		func(i *NamedWatchIdentity) { i.JobName = " padded " },
		func(i *NamedWatchIdentity) { i.CheckName = "bad\nname" },
	} {
		bad := exact
		mutate(&bad)
		if bad.Valid() {
			t.Fatalf("accepted invalid identity: %+v", bad)
		}
	}
}
