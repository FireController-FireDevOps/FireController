package cli

import (
	"testing"
)

func TestCLIFollowingLocalContract(t *testing.T) {

	call, ok := parseReviewFollowing(invocation{subcommand: "follow"}, []string{"7", "--expect-revision", "0", "--key", "first"})
	if !ok || call.reviewFollowing == nil || !call.reviewFollowing.input.Following || call.reviewFollowing.number != 7 {
		t.Fatal(call, ok)
	}
	for _, args := range [][]string{{"7", "--key", "first"}, {"7", "--expect-revision=0"}, {"7", "--expect-revision=0", "--key=a", "--key=b"}} {
		if _, ok := parseReviewFollowing(invocation{subcommand: "follow"}, args); ok {
			t.Fatal("accepted", args)
		}
	}
}
