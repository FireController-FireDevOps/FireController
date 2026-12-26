package reviewexec

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// A review operation either holds a round or is finished. The website shows
// held rounds from the counts built on roundPendingStates, so a new state must
// be placed on one side here before it can go unnoticed there.
func TestEveryOperationStateHoldsARoundOrIsFinished(t *testing.T) {
	finished := []string{"held", "failed", "completed", "cancelled", "rate_limited"}
	word := regexp.MustCompile(`[a-z_]+`)
	placed := append(word.FindAllString(roundPendingStates, -1), finished...)
	slices.Sort(placed)
	if len(slices.Compact(slices.Clone(placed))) != len(placed) {
		t.Fatalf("a state is both pending and finished: %v", placed)
	}
	// These two lists refuse any operation whose state they don't name.
	for path, pattern := range map[string]string{
		"run_selection_snapshot.go":     `\[\]string\{([^}]*)\}, o\.State\)`,
		"../client/review_execution.go": `oneReviewOf\(value\.State, ("queued", "preparing"[^)]*)\)`,
	} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lists := regexp.MustCompile(pattern).FindAllSubmatch(source, -1)
		if len(lists) == 0 {
			t.Fatalf("%s no longer lists the operation states", path)
		}
		for _, list := range lists {
			states := word.FindAllString(string(list[1]), -1)
			slices.Sort(states)
			if !slices.Equal(states, placed) {
				t.Errorf("%s lists %v, but the round rules place %v", path, states, placed)
			}
		}
	}
}
