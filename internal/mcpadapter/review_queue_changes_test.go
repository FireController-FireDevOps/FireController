package mcpadapter

import (
	"strings"
	"testing"
)

func TestMCPQueueChangesLocalContract(t *testing.T) {

	const input = `{"order":[7,2,3],"expected_configuration_revision":9,"idempotency_key":"first"}`
	a, err := queueChangeArguments("review_queue_reorder", []byte(input))
	if err != nil || a.key != "first" || len(a.queueChange.Order) != 3 || a.queueChange.Order[0] != 7 {
		t.Fatal(a, err)
	}
	for _, bad := range []string{"7,2,7", "7", "7,0", "7,null"} {
		if _, err := queueChangeArguments("review_queue_reorder", []byte(strings.Replace(input, "7,2,3", bad, 1))); err == nil {
			t.Fatal("accepted order", bad)
		}
	}
	if _, err := queueChangeArguments("review_queue_restore", []byte(input)); err == nil {
		t.Fatal("restore accepted order")
	}

}
