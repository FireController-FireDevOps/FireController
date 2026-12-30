package publicview

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
)

// Pages without a fresh copy are read a few at a time. One visitor can't take
// every turn, so a busy one doesn't keep the pages from everybody else.
const (
	allReads       = 3
	visitorReads   = 2
	allWaiting     = 256
	visitorWaiting = 64
)

type turns struct {
	slots    chan struct{}
	mu       sync.Mutex
	waiting  int
	visitors map[string]*visitorTurns
}

type visitorTurns struct {
	slots   chan struct{}
	waiting int
}

func newTurns() turns {
	return turns{slots: make(chan struct{}, allReads), visitors: map[string]*visitorTurns{}}
}

type turn struct {
	all     *turns
	visitor *visitorTurns
	who     string
	held    int
}

// join puts a read in the line, unless this visitor or everyone together
// already has too many there.
func (t *turns) join(who string) (*turn, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	reads, waiting := visitorReads, visitorWaiting
	if who == "" { // Could be anyone, so only the overall limits are fair.
		reads, waiting = allReads, allWaiting
	}
	visitor := t.visitors[who]
	if t.waiting >= allWaiting || visitor != nil && visitor.waiting >= waiting {
		return nil, false
	}
	if visitor == nil {
		visitor = &visitorTurns{slots: make(chan struct{}, reads)}
		t.visitors[who] = visitor
	}
	visitor.waiting++
	t.waiting++
	return &turn{all: t, visitor: visitor, who: who}, true
}

// wait returns once the read may start, or false when time ran out.
func (t *turn) wait(ctx context.Context) bool {
	for _, slots := range []chan struct{}{t.visitor.slots, t.all.slots} {
		select {
		case slots <- struct{}{}:
			t.held++
		case <-ctx.Done():
			return false
		}
	}
	return true
}

func (t *turn) leave() {
	if t.held > 1 {
		<-t.all.slots
	}
	if t.held > 0 {
		<-t.visitor.slots
	}
	t.all.mu.Lock()
	defer t.all.mu.Unlock()
	t.all.waiting--
	if t.visitor.waiting--; t.visitor.waiting == 0 {
		delete(t.all.visitors, t.who)
	}
}

var carrierShared = netip.MustParsePrefix("100.64.0.0/10")

// visitorOf tells visitors apart by network address, which is only ever a key
// here. The last forwarded address is the one our own proxy added; anything
// before it is the visitor's word. A home gets a whole IPv6 /64. An internal
// address is a proxy or gateway that many share, so it names nobody: "".
func visitorOf(r *http.Request) string {
	address := ""
	if forwarded := r.Header.Values("X-Forwarded-For"); len(forwarded) > 0 {
		hops := strings.Split(forwarded[len(forwarded)-1], ",")
		address = strings.TrimSpace(hops[len(hops)-1])
	} else if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		address = host
	}
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return ""
	}
	if ip = ip.Unmap(); !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierShared.Contains(ip) {
		return ""
	}
	if ip.Is6() {
		if prefix, err := ip.WithZone("").Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return ip.String()
}
