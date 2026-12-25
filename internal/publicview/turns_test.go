package publicview

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOneVisitorLeavesATurnForOthers(t *testing.T) {
	line := newTurns()
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	var greedy []*turn
	for range visitorWaiting {
		one, ok := line.join("greedy")
		if !ok {
			t.Fatal("refused too early")
		}
		greedy = append(greedy, one)
	}
	if _, ok := line.join("greedy"); ok {
		t.Fatal("one visitor's line has no end")
	}
	for i := range visitorReads {
		if !greedy[i].wait(t.Context()) {
			t.Fatal("no turn")
		}
	}
	if greedy[visitorReads].wait(soon()) {
		t.Fatal("one visitor took every turn")
	}
	other, ok := line.join("other")
	if !ok || !other.wait(soon()) {
		t.Fatal("another visitor got no turn")
	}
	other.leave()
	for _, one := range greedy {
		one.leave()
	}
	if line.waiting != 0 || len(line.visitors) != 0 || len(line.slots) != 0 {
		t.Fatal("something stayed behind", line.waiting, len(line.visitors), len(line.slots))
	}
}

// Behind a gateway that hides who is asking, everyone looks the same.
func TestUnknownVisitorsShareOnlyTheOverallLimits(t *testing.T) {
	line := newTurns()
	for i := range allWaiting {
		one, ok := line.join("")
		if !ok {
			t.Fatal("refused after", i)
		}
		if i < allReads && !one.wait(t.Context()) {
			t.Fatal("no turn")
		}
	}
	if _, ok := line.join(""); ok {
		t.Fatal("the line has no end")
	}
}

func TestVisitorOfBelievesOnlyOurOwnProxy(t *testing.T) {
	for _, one := range []struct{ forwarded, remote, want string }{
		{"", "203.0.113.9:4000", "203.0.113.9"},
		{"203.0.113.9", "127.0.0.1:4000", "203.0.113.9"},
		{"198.51.100.1, 203.0.113.9", "127.0.0.1:4000", "203.0.113.9"},
		{"2001:db8:1:2:3:4:5:6", "127.0.0.1:4000", "2001:db8:1:2::/64"},
		{"nonsense", "127.0.0.1:4000", ""},
		{"203.0.113.9, 10.42.0.1", "10.42.0.7:4000", ""},
		{"192.168.1.4", "127.0.0.1:4000", ""},
		{"100.64.0.3", "127.0.0.1:4000", ""},
		{"fd00::1", "127.0.0.1:4000", ""},
		{"::ffff:10.0.0.1", "127.0.0.1:4000", ""},
		{"", "127.0.0.1:4000", ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = one.remote
		if one.forwarded != "" {
			r.Header.Set("X-Forwarded-For", one.forwarded)
		}
		if got := visitorOf(r); got != one.want {
			t.Errorf("%+v gave %q", one, got)
		}
	}
}

func TestListGoesOnWhenItsLastItemIsGone(t *testing.T) {
	items := []listed{{"a", json.RawMessage(`"a"`)}, {"c", json.RawMessage(`"c"`)}}
	for name, from := range map[string]place{"gone": {After: "b", Sent: 2, limit: 5}, "there": {After: "a", Sent: 1, limit: 5}} {
		body, err := (&Service{}).part(items, from)
		if err != nil || string(body) != `{"items":["c"],"has_more":false}` {
			t.Errorf("%s: %s %v", name, body, err)
		}
	}
	if body, err := (&Service{}).part(items, place{After: "z", Sent: 9, limit: 5}); err != nil || string(body) != `{"items":[],"has_more":false}` {
		t.Errorf("%s %v", body, err)
	}
}
