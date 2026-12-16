package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"net"
	"testing"
)

func TestAppServerFrameFitsRemainingMessageCapacity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		buffered int
		frame    uint64
		want     bool
	}{
		{"empty", 0, 0, true},
		{"inclusive message limit", 0, maxAppServerMessageBytes, true},
		{"inclusive remaining capacity", 1024, maxAppServerMessageBytes - 1024, true},
		{"above remaining capacity", 1024, maxAppServerMessageBytes - 1023, false},
		{"empty continuation at capacity", maxAppServerMessageBytes, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := appServerFrameFits(tc.buffered, tc.frame); got != tc.want {
				t.Fatalf("fits=%t, want %t", got, tc.want)
			}
		})
	}
}

type inMemoryAppServerPongWriter struct {
	net.Conn
	pong bytes.Buffer
}

func (w *inMemoryAppServerPongWriter) Write(p []byte) (int, error) {
	return w.pong.Write(p)
}

func TestAppServerInterleavedPingDoesNotConsumeDataCapacity(t *testing.T) {
	// A lawful fragmented text message lands exactly on the data limit.
	data := bytes.Repeat([]byte{'x'}, maxAppServerMessageBytes-1)
	first := binary.BigEndian.AppendUint64([]byte{0x01, 127}, uint64(len(data)))
	stream := append(first, data...)
	stream = append(stream, 0x89, 2, 'o', 'k') // unmasked server ping
	stream = append(stream, 0x80, 1, '!')      // final text continuation

	w := &inMemoryAppServerPongWriter{}
	rpc := &appServerRPC{conn: w, reader: bufio.NewReader(bytes.NewReader(stream))}
	message, err := rpc.read()
	if err != nil || len(message) != maxAppServerMessageBytes || !bytes.Equal(message[:len(data)], data) || message[len(data)] != '!' {
		t.Fatalf("data message length=%d, err=%v", len(message), err)
	}
	got := w.pong.Bytes()
	if len(got) != 8 || got[0] != 0x8A || got[1] != 0x82 || got[6]^got[2] != 'o' || got[7]^got[3] != 'k' {
		t.Fatal("expected one masked pong echoing the ping")
	}
}
