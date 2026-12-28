package client_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCommandWaitsContinuationRequiresItems(t *testing.T) {
	for _, tc := range []struct {
		name, after string
		response    client.CommandWaitPage
		valid       bool
	}{
		{"empty continuation repeats requested cursor", "a", client.CommandWaitPage{Items: []client.CommandWait{}, NextAfter: "a"}, false},
		{"empty continuation on first page", "", client.CommandWaitPage{Items: []client.CommandWait{}, NextAfter: "a"}, false},
		{"empty terminal page after cursor", "a", client.CommandWaitPage{Items: []client.CommandWait{}}, true},
		{"empty first terminal page", "", client.CommandWaitPage{Items: []client.CommandWait{}}, true},
		{"valid advancing continuation", "a", client.CommandWaitPage{Items: []client.CommandWait{{BlockerID: "b", CommandID: "abc-1"}, {BlockerID: "c", CommandID: "abc-2"}}, NextAfter: "c"}, true},
		{"nonempty terminal page", "a", client.CommandWaitPage{Items: []client.CommandWait{{BlockerID: "b", CommandID: "abc-1"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := waitServer(t, func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/wake/commands" ||
					query.Get("host") != "host-one" || query.Get("after") != tc.after || query.Has("after") != (tc.after != "") {
					t.Errorf("incorrect command-wait page request: %s %s", r.Method, r.URL)
				}
				write(w, http.StatusOK, tc.response)
			})
			c := newClient(t, server)
			page, err := c.CommandWaits(t.Context(), "host-one", tc.after)
			if !tc.valid {
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(page, client.CommandWaitPage{}) {
					t.Fatal("invalid continuation retained page data")
				}
			} else if err != nil || !reflect.DeepEqual(page, tc.response) {
				t.Fatalf("valid page rejected: %+v, %v", page, err)
			}
		})
	}
}
