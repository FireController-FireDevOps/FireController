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
)

// codexControlSocket is the managed Codex app-server ("codex app-server
// daemon"). Chats opened in the Codex app through its remote-control
// registration live there, and only a client of that process can steer them.
func codexControlSocket() string {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(dir) {
			return ""
		}
		home = filepath.Join(dir, ".codex")
	}
	if !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, "app-server-control", "app-server-control.sock")
}

// loadCodexThread makes sure the shared app-server has the thread loaded, so
// it runs the thread's queue by itself. The app-server unloads a chat once the
// Codex app lets go of it, and nothing runs an unloaded chat's queue until a
// client resumes it, so a queued wake would otherwise wait until the chat is
// next opened. It returns true when it loaded the thread. The helper
// unsubscribes at once: it only needs the thread loaded, not its events.
func loadCodexThread(ctx context.Context, socket, thread string) (bool, error) {
	if socket == "" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	st, err := os.Lstat(socket)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch {
	case st.Mode()&os.ModeSymlink != 0:
		socket, err = resolveManagedCodexSocket(socket, st)
		if err != nil {
			return false, err
		}
	case st.Mode()&os.ModeSocket == 0:
		return false, errors.New("Codex control path is not a local socket")
	}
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
	ctx    context.Context
	stop   func() bool
}

func dialAppServer(ctx context.Context, socket string) (*appServerRPC, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("shared Codex app-server: %w", err)
	}
	if err := verifyCodexSocketPeer(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return initializeAppServer(ctx, conn)
}

var errUnverifiedCodexPeer = errors.New("could not verify that the Codex control socket peer is the current user")

// Authenticate the connected endpoint before sending even the upgrade, not
// merely an owner inferred from its filesystem entry. Both the managed alias
// and the direct socket use this check.
func verifyCodexSocketPeer(conn net.Conn) error {
	return checkPeer(conn, os.Geteuid())
}
func checkPeer(conn net.Conn, uid int) error {
	socket, ok := conn.(*net.UnixConn)
	if !ok {
		return errUnverifiedCodexPeer
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return errUnverifiedCodexPeer
	}
	verified := false
	if err := raw.Control(func(fd uintptr) { verified = codexPeerIsUser(fd, uid) }); err != nil || !verified {
		return errUnverifiedCodexPeer
	}
	return nil
}

// DialContext stops owning the connected socket after dial. Keep the caller's
// cancellation active across upgrade and all subsequent requests.
func initializeAppServer(ctx context.Context, conn net.Conn) (*appServerRPC, error) {
	rpc := &appServerRPC{conn: conn, reader: bufio.NewReader(conn), ctx: ctx}
	rpc.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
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
		return nil, rpc.interrupted(err)
	}
	response, err := http.ReadResponse(rpc.reader, nil)
	if err != nil {
		return nil, rpc.interrupted(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) {
		return nil, fmt.Errorf("app-server upgrade: %s", response.Status)
	}
	// Older app-server versions gate thread/resume.excludeTurns on this
	// opt-in. Keep resume metadata-only rather than falling back to history.
	if err := rpc.call("initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "fc-wake", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true},
	}, nil); err != nil {
		return nil, rpc.interrupted(err)
	}
	if err := rpc.write(map[string]any{"method": "initialized"}); err != nil {
		return nil, rpc.interrupted(err)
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

func (r *appServerRPC) interrupted(err error) error {
	if r.ctx != nil && r.ctx.Err() != nil {
		return r.ctx.Err()
	}
	return err
}

type rpcRejection struct{ error }

// call sends one request and reads until its reply, skipping notifications.
func (r *appServerRPC) call(method string, params any, result any) error {
	r.next++
	id := r.next
	if err := r.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return r.interrupted(err)
	}
	for {
		data, err := r.read()
		if err != nil {
			return fmt.Errorf("%s: %w", method, r.interrupted(err))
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

const maxAppServerMessageBytes = 4 << 20

func appServerFrameFits(messageBytes int, frameBytes uint64) bool {
	return messageBytes >= 0 && messageBytes <= maxAppServerMessageBytes &&
		frameBytes <= uint64(maxAppServerMessageBytes-messageBytes)
}

// read returns the next complete text message, answering pings and joining
// continuation frames.
func (r *appServerRPC) read() ([]byte, error) {
	var message []byte
	fragmented := false
	for {
		head := make([]byte, 2)
		if _, err := io.ReadFull(r.reader, head); err != nil {
			return nil, err
		}
		final, opcode := head[0]&0x80 != 0, head[0]&0x0f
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
			// Control frames do not change the data-message state.
		default:
			return nil, fmt.Errorf("unsupported app-server frame opcode")
		}
		length := uint64(head[1] & 0x7f)
		switch length {
		case 126:
			ext := make([]byte, 2)
			if _, err := io.ReadFull(r.reader, ext); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext))
			if length < 126 {
				return nil, fmt.Errorf("app-server frame length uses a non-minimal encoding")
			}
		case 127:
			ext := make([]byte, 8)
			if _, err := io.ReadFull(r.reader, ext); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(ext)
			if length < 1<<16 || length>>63 != 0 {
				return nil, fmt.Errorf("app-server frame length uses an invalid 64-bit encoding")
			}
		}
		// Close, ping and pong never append to the assembled data message.
		// Keep the cumulative guard on every frame that can reach append.
		control := opcode == 0x8 || opcode == 0x9 || opcode == 0xA
		if opcode >= 8 && (!final || length > 125) || !control && !appServerFrameFits(len(message), length) {
			return nil, fmt.Errorf("app-server frame too large (%d bytes)", length)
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
