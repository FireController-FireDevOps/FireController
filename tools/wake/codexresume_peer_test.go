package main

import (
	"errors"
	"net"
	"testing"
)

func TestVerifyCodexSocketPeerRejectsUnverifiableTransport(t *testing.T) {
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	if err := verifyCodexSocketPeer(conn); !errors.Is(err, errUnverifiedCodexPeer) {
		t.Fatalf("unverifiable transport: %v", err)
	}
}
