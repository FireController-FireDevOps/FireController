package client

import (
	"bufio"
	"strings"
	"testing"
)

func TestHostWakeObservedKeepaliveOnlyCompleteFrame(t *testing.T) {
	for _, tc := range []struct {
		wire string
		want int
	}{
		{": keepalive\n\n", 1},
		{": keepalive\n", 0},
		{": arbitrary comment\n\n", 0},
		{": keepalive\nunknown: malformed\n\n", 0},
	} {
		n := 0
		reader := messageWaitReader{reader: bufio.NewReader(strings.NewReader(tc.wire)), onKeepalive: func() { n++ }}
		_, _ = reader.next()
		if n != tc.want {
			t.Fatalf("wire %q: observed %d want %d", tc.wire, n, tc.want)
		}
	}
}
