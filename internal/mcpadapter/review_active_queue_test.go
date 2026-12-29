package mcpadapter

import (
	"testing"
)

func TestMCPActiveQueueLocalContract(t *testing.T) {

	p, active, err := reviewActiveQueueArguments([]byte(`{"active":true,"cursor":"next","limit":100}`))
	if err != nil || !active || p.Limit != 100 || p.Cursor != "next" {
		t.Fatal(p, active, err)
	}
	for _, s := range []string{`{"active":null}`, `{"active":1}`, `{"active":true,"active":false}`, `{"limit":101}`, `{"cursor":""}`} {
		if _, _, err := reviewActiveQueueArguments([]byte(s)); err == nil {
			t.Fatal("accepted", s)
		}
	}
}
