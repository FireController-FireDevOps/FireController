package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// errSteerUnknown means the chat may have received the text. Do not queue a duplicate.
var errSteerUnknown = errors.New("steer outcome unknown")

// errNotSteered means the chat is not running a turn on the shared Codex
// app-server, so the wake falls back to the queue.
var errNotSteered = errors.New("not steered")

// codexControlSocket is the managed Codex app-server ("codex app-server
// daemon"). Chats opened in the Codex app through its remote-control
// registration live there, and only a client of that process can steer them.
func codexControlSocket() string {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, _ := os.UserHomeDir()
		home = filepath.Join(dir, ".codex")
	}
	return filepath.Join(home, "app-server-control", "app-server-control.sock")
}

// steerCodex adds the text to the thread's running turn (turn/steer) when the
// thread is loaded on the shared app-server and a turn is in progress. Any
// other state returns errNotSteered.
func steerCodex(ctx context.Context, socket, thread, text string) error {
	if _, err := os.Stat(socket); err != nil {
		return fmt.Errorf("%w: no shared Codex app-server", errNotSteered)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, socket)
	if err != nil {
		return err
	}
	defer rpc.Close()

	var loaded struct {
		Data []string `json:"data"`
	}
	if err := rpc.call("thread/loaded/list", map[string]any{}, &loaded); err != nil {
		return err
	}
	if !slices.Contains(loaded.Data, thread) {
		return fmt.Errorf("%w: chat is not open on the shared Codex app-server", errNotSteered)
	}
	var turns struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := rpc.call("thread/turns/list", map[string]any{"threadId": thread, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}, &turns); err != nil {
		return err
	}
	if len(turns.Data) == 0 || turns.Data[0].Status != "inProgress" {
		return fmt.Errorf("%w: chat is idle", errNotSteered)
	}
	params := map[string]any{
		"threadId":       thread,
		"expectedTurnId": turns.Data[0].ID,
		"input":          []map[string]any{{"type": "text", "text": text}},
	}
	if err := rpc.call("turn/steer", params, nil); err != nil {
		var refusal *rpcRejection
		if !errors.As(err, &refusal) {
			return fmt.Errorf("%w: %v", errSteerUnknown, err)
		}
		// A turn that ended in between, or a turn kind Codex will not steer
		// (such as a goal turn), still takes the wake through the queue.
		return fmt.Errorf("%w: turn/steer: %v", errNotSteered, err)
	}
	return nil
}

// loadCodexThread makes sure the shared app-server has the thread loaded, so
// it runs the thread's queue by itself. The app-server unloads a chat once the
// Codex app lets go of it, and nothing runs an unloaded chat's queue until a
// client resumes it, so a queued wake would otherwise wait until the chat is
// next opened. It returns true when it loaded the thread. The helper
// unsubscribes at once: it only needs the thread loaded, not its events.
func loadCodexThread(ctx context.Context, socket, thread string) (bool, error) {
	if _, err := os.Stat(socket); err != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, socket)
	if err != nil {
		return false, err
	}
	defer rpc.Close()
	var loaded struct {
		Data []string `json:"data"`
	}
	if err := rpc.call("thread/loaded/list", map[string]any{}, &loaded); err != nil {
		return false, err
	}
	if slices.Contains(loaded.Data, thread) {
		return false, nil
	}
	if err := rpc.call("thread/resume", map[string]any{"threadId": thread, "excludeTurns": true}, nil); err != nil {
		return false, err
	}
	if err := rpc.call("thread/unsubscribe", map[string]any{"threadId": thread}, nil); err != nil {
		return true, err
	}
	return true, nil
}

// appServerRPC speaks JSON-RPC to the app-server control socket, which serves
// a WebSocket (text frames) over the Unix socket.
type appServerRPC struct {
	conn   net.Conn
	reader *bufio.Reader
	next   int
	stop   func() bool
}

// checkPeer refuses a socket served by another user, who could otherwise read
// the messages meant for a chat.
func checkPeer(conn net.Conn, want int) error {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("not a Unix socket")
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return err
	}
	uid, err := peerUID(raw)
	if err != nil {
		return err
	}
	if uid != want {
		return fmt.Errorf("the socket belongs to user %d, not %d", uid, want)
	}
	return nil
}

func dialAppServer(ctx context.Context, socket string) (*appServerRPC, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("%w: shared Codex app-server: %v", errNotSteered, err)
	}
	if err := checkPeer(conn, os.Getuid()); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: shared Codex app-server: %v", errNotSteered, err)
	}
	// A deadline alone does not end a blocked read when the caller cancels.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	rpc := &appServerRPC{conn: conn, reader: bufio.NewReader(conn), stop: stop}
	ready := false
	defer func() {
		if !ready {
			_ = rpc.Close()
		}
	}()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	requestKey := base64.StdEncoding.EncodeToString(key)
	accept := sha1.Sum([]byte(requestKey + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	request := "GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + requestKey + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		return nil, err
	}
	response, err := http.ReadResponse(rpc.reader, nil)
	if err != nil {
		return nil, err
	}
	response.Body.Close()
	// Only a WebSocket server that read this request's key can answer it.
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) {
		return nil, fmt.Errorf("app-server upgrade: %s", response.Status)
	}
	if err := rpc.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "fc-wake", "version": "1"}}, nil); err != nil {
		return nil, err
	}
	if err := rpc.write(map[string]any{"method": "initialized"}); err != nil {
		return nil, err
	}
	ready = true
	return rpc, nil
}

func (r *appServerRPC) Close() error {
	if r.stop != nil {
		r.stop()
	}
	return r.conn.Close()
}

type rpcRejection struct{ error }

// call sends one request and reads until its reply, skipping notifications.
func (r *appServerRPC) call(method string, params any, result any) error {
	r.next++
	id := r.next
	if err := r.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		data, err := r.read()
		if err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		var reply struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &reply) != nil || reply.ID == nil || *reply.ID != id || reply.Method != "" {
			continue
		}
		if reply.Error != nil {
			return &rpcRejection{fmt.Errorf("%s: %s", method, reply.Error.Message)}
		}
		if result != nil {
			return json.Unmarshal(reply.Result, result)
		}
		return nil
	}
}

// write sends one masked text frame, as a WebSocket client must.
func (r *appServerRPC) write(message any) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return err
	}
	header := []byte{0x81}
	switch n := len(payload); {
	case n < 126:
		header = append(header, 0x80|byte(n))
	case n < 1<<16:
		header = append(header, 0x80|126, byte(n>>8), byte(n))
	default:
		header = append(header, 0x80|127)
		header = binary.BigEndian.AppendUint64(header, uint64(n))
	}
	mask := make([]byte, 4)
	_, _ = rand.Read(mask)
	frame := append(header, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	_, err = r.conn.Write(frame)
	return err
}

const maxAppServerMessageBytes uint64 = 64 << 20

// read returns the next complete text message, answering pings and joining
// continuation frames.
func (r *appServerRPC) read() ([]byte, error) {
	return r.readMessage(maxAppServerMessageBytes)
}

func (r *appServerRPC) readMessage(limit uint64) ([]byte, error) {
	var message []byte
	fragmented := false
	for {
		head := make([]byte, 2)
		if _, err := io.ReadFull(r.reader, head); err != nil {
			return nil, err
		}
		final, opcode := head[0]&0x80 != 0, head[0]&0x0f
		length := uint64(head[1] & 0x7f)
		switch length {
		case 126:
			ext := make([]byte, 2)
			if _, err := io.ReadFull(r.reader, ext); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext))
		case 127:
			ext := make([]byte, 8)
			if _, err := io.ReadFull(r.reader, ext); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(ext)
		}
		if length > maxAppServerMessageBytes {
			return nil, fmt.Errorf("app-server frame too large (%d bytes)", length)
		}
		switch opcode {
		case 0x0:
			if !fragmented {
				return nil, fmt.Errorf("app-server continuation without a fragmented text message")
			}
		case 0x1:
			if fragmented {
				return nil, fmt.Errorf("app-server text frame interrupted a fragmented text message")
			}
			fragmented = !final
		case 0x8, 0x9, 0xA:
			// Control frames are never fragmented and carry at most 125
			// bytes; a longer ping could not be answered in one frame.
			if !final || length > 125 {
				return nil, fmt.Errorf("invalid app-server control frame")
			}
		default:
			return nil, fmt.Errorf("unsupported app-server frame opcode")
		}
		// Control frames handled below do not contribute to the message.
		// Check accumulated data before allocating or reading the next payload.
		switch opcode {
		case 0x8, 0x9, 0xA:
		default:
			if length > limit-uint64(len(message)) {
				return nil, fmt.Errorf("app-server message exceeds %d bytes", limit)
			}
		}
		var mask []byte
		if head[1]&0x80 != 0 {
			mask = make([]byte, 4)
			if _, err := io.ReadFull(r.reader, mask); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(r.reader, payload); err != nil {
			return nil, err
		}
		for i := range payload {
			if mask != nil {
				payload[i] ^= mask[i%4]
			}
		}
		switch opcode {
		case 0x8:
			return nil, io.EOF
		case 0x9:
			if err := r.control(0xA, payload); err != nil {
				return nil, err
			}
			continue
		case 0xA:
			continue
		}
		message = append(message, payload...)
		if final {
			return message, nil
		}
	}
}

func (r *appServerRPC) control(opcode byte, payload []byte) error {
	mask := make([]byte, 4)
	_, _ = rand.Read(mask)
	frame := []byte{0x80 | opcode, 0x80 | byte(len(payload))}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	_, err := r.conn.Write(frame)
	return err
}
