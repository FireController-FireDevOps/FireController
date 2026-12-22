package main

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestAppServerReadMessageIncludesContinuationInLimit(t *testing.T) {
	const limit uint64 = 4
	t.Run("accepts exact limit", func(t *testing.T) {
		// A pong between data frames is not part of the message.
		frame := []byte{0x01, 2, 'a', 'b', 0x8a, 1, 'p', 0x80, 2, 'c', 'd'}
		rpc := &appServerRPC{reader: bufio.NewReader(bytes.NewReader(frame))}
		got, err := rpc.readMessage(limit)
		if err != nil || string(got) != "abcd" {
			t.Fatalf("read exact-limit message = %q, %v", got, err)
		}
	})
	t.Run("checks size before reading a continuation payload", func(t *testing.T) {
		// Buffer three ordinary bytes, then supply only the next frame header.
		frame := []byte{0x01, 3, 'a', 'b', 'c', 0x80, 2}
		rpc := &appServerRPC{reader: bufio.NewReader(bytes.NewReader(frame))}
		got, err := rpc.readMessage(limit)
		if got != nil || err == nil || !strings.Contains(err.Error(), "app-server message exceeds 4 bytes") {
			t.Fatalf("read above-limit message = %q, %v", got, err)
		}
	})
}
