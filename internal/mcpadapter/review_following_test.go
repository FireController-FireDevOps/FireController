package mcpadapter

import (
	"testing"
)

func TestMCPFollowingLocalContract(t *testing.T) {

	const input = `{"pull_number":7,"expected_revision":0,"following":false,"idempotency_key":"first"}`
	a, err := followingArguments("review_following_update", []byte(input))
	if err != nil || a.following.Following || a.key != "first" {
		t.Fatal(a, err)
	}
	if _, err := followingArguments("review_following_read", []byte(input)); err == nil {
		t.Fatal("read accepted write fields")
	}
	if _, err := followingArguments("review_following_update", []byte(`{"pull_number":7,"expected_revision":0,"idempotency_key":"first"}`)); err == nil {
		t.Fatal("omission became false")
	}

}
