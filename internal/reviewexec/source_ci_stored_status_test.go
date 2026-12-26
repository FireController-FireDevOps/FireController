package reviewexec

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// A record saved before statuses carried their App has no AppID key. It must
// still read back, or the page of a merged PR fails for good.
func TestSourceCIReadsStatusesStoredWithoutApp(t *testing.T) {
	target := reviewprovider.CITarget{Repository: "example/project", RepositoryID: 1, PullNumber: 7, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "main"}
	observation := sourceCIAppStatusObservation(target, "success", false)
	for i := range observation.Results.Statuses {
		observation.Results.Statuses[i].AppID = 0
	}
	raw, err := json.Marshal(observation)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"Statuses":[{"ID":`) == false {
		t.Fatalf("fixture has no stored status: %s", raw)
	}
	at := strings.Index(string(raw), `"Statuses":[`)
	if status := string(raw)[at : at+strings.IndexByte(string(raw)[at:], '}')]; strings.Contains(status, "AppID") {
		t.Fatalf("status without an App stores the key: %s", status)
	}
	source := SourceObservation{RepositoryID: 1, RepositoryName: target.Repository, PullNumber: 7, HeadSHA: target.HeadSHA, BaseSHA: target.BaseSHA, BaseRef: "main", ParentSHA: target.BaseSHA, ObservedAt: observation.StartedAt.Format(time.RFC3339Nano)}
	r := sourceRefresh{SourceRefreshOperation: SourceRefreshOperation{State: "completed", IncludeCI: true, Observation: &source}}
	if err := decodeSourceCI(string(raw), &r); err != nil {
		t.Fatal(err)
	}
}
