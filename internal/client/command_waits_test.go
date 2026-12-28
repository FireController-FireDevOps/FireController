package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"testing"
)

func TestCommandWaitsCheckPageAndCommandID(t *testing.T) {
	for _, tc := range []struct {
		command, after string
		ok             bool
	}{{"abc-1", "b", true}, {"-x", "b", false}, {"a/b", "b", false}, {"abc-1", "a", false}} {
		page := client.CommandWaitPage{Items: []client.CommandWait{{BlockerID: "b", CommandID: tc.command}}, NextAfter: tc.after}
		c, _ := progressResponseClient(t, progressJSON(t, page))
		if _, err := c.CommandWaits(t.Context(), "host", "a"); (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
