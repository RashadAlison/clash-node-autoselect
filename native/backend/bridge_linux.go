//go:build linux

package backend

import (
	"bufio"
	"bytes"
	"clash-node-autoselect/native/control"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
	"unicode/utf8"
)

var errBridge = errors.New("本机控制服务通信失败")

// RunDesktop forwards a trusted child process's stdio to the existing user
// service. It owns no selector, credentials, state files, or listening socket.
func RunDesktop(ctx context.Context, manage bool, in io.Reader, out io.Writer) error {
	return bridge(ctx, "/run/clash-node-autoselect-native/control.sock", manage, in, out)
}

func bridge(ctx context.Context, path string, manage bool, in io.Reader, out io.Writer) error {
	s := control.Server{
		ReadOnly:   !manage,
		SafeErrors: desktopErrors,
		Handle: func(ctx context.Context, req control.Request) (reply, error) {
			return forwardDesktop(ctx, path, req)
		},
	}
	if err := s.Serve(ctx, in, out); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errBridge
	}
	return nil
}

func forwardDesktop(ctx context.Context, path string, req control.Request) (reply, error) {
	// Re-encode only fields accepted by the control protocol. JSON escaping
	// may increase the encoded size, so check the outgoing record as well.
	data, err := json.Marshal(req)
	if err != nil || len(data)+1 > control.MaxRequest {
		return nil, errBridge
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, errBridge
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	c, ok := conn.(*net.UnixConn)
	if !ok || !peer(c) || c.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil || ctx.Err() != nil {
		return nil, errBridge
	}
	if n, err := c.Write(append(data, '\n')); err != nil || n != len(data)+1 {
		return nil, errBridge
	}
	timeout := 4 * time.Second
	if req.Op != "status" {
		timeout = 55 * time.Second
	}
	if c.SetReadDeadline(time.Now().Add(timeout)) != nil {
		return nil, errBridge
	}
	line, err := bufio.NewReader(io.LimitReader(c, control.MaxReply)).ReadBytes('\n')
	if err != nil || !utf8.Valid(line) {
		return nil, errBridge
	}
	return desktopReply(req.Op, line)
}

type desktopNode struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Region   string `json:"region"`
	Samples  []int  `json:"samples"`
	At       int64  `json:"at"`
	LastAt   int64  `json:"last_at"`
	LastMS   int    `json:"last_ms"`
	Standby  bool   `json:"standby"`
	Isolated int64  `json:"isolated"`
}

// Project the service reply onto the public schema. Never echo an unknown
// message or relay arbitrary extra data, even if the peer runs under our UID.
func desktopReply(op string, line []byte) (reply, error) {
	var version int
	var ok *bool
	var message, revision string
	fields := reply{"v": &version, "ok": &ok, "message": &message}
	if op == "status" {
		fields["revision"] = &revision
		fields["pool"] = new(control.PoolStatus)
		fields["probes"] = new(control.ProbeStatus)
		fields["health"] = new(lineReport)
		fields["choices"] = new(map[string]string)
		fields["decision"] = new(struct {
			Action *string `json:"action"`
			Target *string `json:"target"`
			Reason *string `json:"reason"`
		})
		fields["mode"], fields["current"] = new(string), new(string)
		fields["groups"], fields["until"] = new(int), new(int64)
		fields["nodes"], fields["events"] = new([]desktopNode), new([]Event)
		fields["online"], fields["monitoring"] = new(bool), new(bool)
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errBridge
	}
	result := reply{}
	for decoder.More() {
		token, err := decoder.Token()
		key, valid := token.(string)
		dst := fields[key]
		if err != nil || !valid || dst == nil || decoder.Decode(dst) != nil {
			return nil, errBridge
		}
		result[key] = dst
		delete(fields, key) // Reject a second encoding of the same key.
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || version != 1 || ok == nil {
		return nil, errBridge
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errBridge
	}
	if !*ok {
		for _, safe := range desktopErrors {
			if message == safe.Error() {
				return nil, safe
			}
		}
		return nil, errBridge
	}
	if op != "status" {
		return nil, nil
	}
	if message != "" && message != "维护中，暂停选点" && message != "只读影子实例，禁止切换" && message != badUsage.Error() {
		return nil, errBridge
	}
	if len(revision) != 64 {
		return nil, errBridge
	}
	if _, err := hex.DecodeString(revision); err != nil {
		return nil, errBridge
	}
	return result, nil
}
