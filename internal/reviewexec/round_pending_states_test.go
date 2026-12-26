package reviewexec

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A review operation holds a round, holds none but may still go on, or is
// finished. The website shows held rounds from the counts built on
// roundPendingStates, so a new state must be placed here before it can go
// unnoticed there. A held operation is not finished while its Hosted reply wait
// runs: the website names that one from the lane's reply_wait instead
// (waitsForCodeRabbit in webapp/src/review-progress.ts).
func TestEveryOperationStateHasItsPlaceInTheRounds(t *testing.T) {
	mayGoOn := []string{"held"}
	finished := []string{"failed", "completed", "cancelled", "rate_limited"}
	if website, err := os.ReadFile("../../webapp/src/review-progress.ts"); err != nil || !strings.Contains(string(website), "c.reply_wait?.state === 'waiting'") {
		t.Fatalf("the website no longer names a held request that waits for CodeRabbit: %v", err)
	}
	word := regexp.MustCompile(`[a-z_]+`)
	placed := slices.Concat(word.FindAllString(roundPendingStates, -1), mayGoOn, finished)
	slices.Sort(placed)
	if len(slices.Compact(slices.Clone(placed))) != len(placed) {
		t.Fatalf("a state has more than one place: %v", placed)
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
