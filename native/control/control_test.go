package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

const status = `{"v":1,"op":"status"}`
const rev = "0123456789ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef"
const resume = `{"v":1,"op":"resume","revision":"` + rev + `"}`
const change = `{"target":"节点 🚀","op":"switch","revision":"` + rev + `","v":1}`
const setPool = `{"v":1,"op":"set_pool","revision":"` + rev + `","pool":`
const setProbes = `{"v":1,"op":"set_probes","revision":"` + rev + `","settings":{"daily_limit":0,"interval_minutes":5,"standby_seconds":60,"full_hours":6}}`
const include = `{"names":["节点 🚀","A"],"mode":"include","regions":["US","ZZ"],"sources":["demo"],"keywords":["Fast"],"exceptions":["B"],"match_all":true}`

func TestRequests(t *testing.T) {
	fields := Reply{"v": -1, "ok": false, "nodes": []string{"one", "two"}}
	var calls []Request
	server := Server{Handle: func(ctx context.Context, r Request) (Reply, error) {
		if ctx != t.Context() {
			t.Error("lost handler context")
		}
		calls = append(calls, r)
		if r.Op == "status" {
			return fields, nil
		}
		return nil, nil
	}}
	for _, line := range []string{status, change + "\n", resume + "\r\n", setPool + include + "}", setProbes} {
		r := server.Respond(t.Context(), []byte(line))
		if r["v"] != 1 || r["ok"] != true {
			t.Fatal("missing success envelope")
		}
		if line == status && !reflect.DeepEqual(fields["nodes"], r["nodes"]) {
			t.Fatal("lost status data")
		}
	}
	if fields["v"] != -1 || fields["ok"] != false {
		t.Fatal("server mutated handler data")
	}
	want := []Request{
		{V: 1, Op: "status"}, {V: 1, Op: "switch", Target: "节点 🚀", Revision: rev}, {V: 1, Op: "resume", Revision: rev},
		{V: 1, Op: "set_pool", Revision: rev, Pool: &Pool{
			Mode: "include", Names: []string{"节点 🚀", "A"}, Regions: []string{"US", "ZZ"},
			Sources: []string{"demo"}, Keywords: []string{"Fast"}, Exceptions: []string{"B"}, MatchAll: true,
		}},
		{V: 1, Op: "set_probes", Revision: rev, Settings: &ProbeSettings{0, 5, 60, 6}},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatal("wrong requests", calls)
	}
	for _, req := range want {
		line, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := parse(line); !ok || !reflect.DeepEqual(r, req) {
			t.Fatalf("failed to round trip %s", req.Op)
		}
	}
}

func TestProbeSettings(t *testing.T) {
	if !(ProbeSettings{1_000_000, 180, 180, 24}).Valid() {
		t.Fatal("upper limits rejected")
	}
	for _, edit := range [][2]string{
		{`"revision":"` + rev + `",`, ""}, {"set_probes", "resume"}, {`"settings":`, `"pool":`},
		{`"daily_limit":0,`, ""}, {`"daily_limit":0`, `"daily_limit":null`}, {"daily_limit", "Daily_limit"},
		{":0,", ":0.0,"}, {":0,", ":-1,"}, {":0,", ":1000001,"}, {":0,", `:0,"daily_limit":1,`},
		{":0,", fmt.Sprintf(`:0,"scheduled":%d,`, 1)}, {":5,", ":4,"}, {":5,", ":181,"},
		{":60,", ":59,"}, {":60,", ":181,"}, {":6}", ":5}"}, {":6}", ":25}"},
	} {
		if _, ok := parse([]byte(strings.Replace(setProbes, edit[0], edit[1], 1))); ok {
			t.Errorf("accepted invalid edit %q", edit)
		}
	}
}

func TestPool(t *testing.T) {
	for _, pool := range []string{
		`{"mode":"all","names":[]}`, `{"mode":"exclude","names":["A"]}`,
		`{"mode":"include","names":[],"regions":["US"]}`, `{"mode":"exclude","names":[],"sources":["demo"]}`,
		`{"mode":"include","names":[],"keywords":["fast"],"match_all":false}`,
	} {
		if _, ok := parse([]byte(setPool + pool + "}")); !ok {
			t.Errorf("rejected %s", pool)
		}
	}
	for _, pool := range []string{
		"null", "[]", "{}", `{"mode":"all"}`, `{"mode":"all","names":null}`, `{"names":[]}`,
		`{"mode":"all","names":["A"]}`, `{"mode":"include","names":[]}`, `{"mode":"exclude","names":[]}`,
		`{"mode":"other","names":["A"]}`, `{"mode":"include","names":["A","\u0041"]}`,
		`{"mode":"include","names":[" "]}`, `{"mode":"exclude","names":["a\nb"]}`,
		`{"mode":"include","names":["\uD800"]}`, `{"mode":"exclude","names":[null]}`,
		`{"mode":"all","names":[],"available":[]}`, `{"mode":"all","Names":[]}`,
		`{"mode":"all","mode":"all","names":[]}`, `{"mode":"all","names":[],"names":[]}`,
		`{"mode":"include","regions":["US"]}`, `{"mode":"include","names":[],"exceptions":["A"]}`,
		`{"mode":"all","names":[],"regions":["US"]}`, `{"mode":"all","names":[],"match_all":true}`,
		`{"mode":"all","names":[],"exceptions":["A"]}`,
	} {
		if _, ok := parse([]byte(setPool + pool + "}")); ok {
			t.Errorf("accepted %s", pool)
		}
	}
	for _, extra := range []string{
		`"regions":["us"]`, `"regions":["USA"]`, `"regions":["U1"]`, `"regions":["US","US"]`,
		`"sources":["x","x"]`, `"sources":[" "]`, `"keywords":[" a"]`, `"keywords":["A","a"]`,
		`"exceptions":["x","x"]`, `"exceptions":["a\tb"]`, `"metadata":[]`, `"Match_all":true`,
		`"match_all":"true"`, `"match_all":false,"match_\u0061ll":true`, `"keywords":[{}]`,
		`"match_all":null`, `"sources":null`, `"regions":null`, `"keywords":null`, `"exceptions":null`,
	} {
		if _, ok := parse([]byte(setPool + `{"mode":"exclude","names":["A"],` + extra + "}}")); ok {
			t.Errorf("accepted %s", extra)
		}
	}
	if (Pool{Mode: "include", Names: []string{"\xff"}}).Valid() {
		t.Fatal("accepted invalid UTF-8")
	}
}

func TestBadRequestsNeverReachHandler(t *testing.T) {
	server := Server{Handle: func(context.Context, Request) (Reply, error) {
		t.Fatal("invalid request reached handler")
		return nil, nil
	}}
	bad := []string{
		"", "null", "true", "1", "[]", "{}", "[", status[:len(status)-1], status + "null",
		status + status, status + " trailing", status + "\n\n", status + "\r", status + "\n" + resume,
		`{"v":1.0,"op":"status"}`, `{"v":1e0,"op":"status"}`, `{"v":"1","op":"status"}`,
		`{"v":0,"op":"status"}`, `{"v":2,"op":"status"}`, `{"op":"status"}`, `{"v":1}`,
		`{"V":1,"op":"status"}`, `{"v":1,"OP":"status"}`, `{"v":1,"op":"STATUS"}`,
		`{"v":1,"v":1,"op":"status"}`, `{"v":1,"op":"recover","\u006fp":"status"}`,
		`{"v":1,"op":"status","extra":null}`, `{"v":1,"op":"status","target":null}`,
		`{"v":1,"op":"status","at":12}`, `{"v":1,"op":"status","target":"other"}`,
		`{"v":1,"op":"status","revision":"` + rev + `"}`, `{"v":1,"op":"status",}`,
		`{"v":1,"op":null}`, `{"v":1,"op":["status"]}`, `{"v":1,"op":{"name":"status"}}`,
		`{"v":1,"op":"resume"}`, `{"v":1,"op":"switch","target":"A"}`,
		`{"v":1,"op":"set_probes","revision":"` + rev + `"}`, `{"v":1,"op":"set_probes","revision":"` + rev + `","settings":null}`,
		`{"v":1,"op":"set_pool","revision":"` + rev + `"}`, `{"v":1,"op":"set_pool","pool":` + include + "}",
		setPool + include + `,"target":"A"}`, setPool + include + `,"pool":` + include + "}",
		strings.Replace(resume, "resume", "switch", 1), strings.Replace(change, "switch", "resume", 1),
		strings.Replace(change, rev, rev[1:], 1), strings.Replace(resume, rev, rev+"0", 1),
		strings.Replace(change, rev, strings.Repeat("x", 64), 1),
		strings.Replace(change, "节点 🚀", "", 1), strings.Replace(change, "节点 🚀", "   ", 1),
		strings.Replace(change, "节点 🚀", "\xff", 1), strings.Replace(change, "节点 🚀", `\uD800`, 1),
		strings.Replace(change, "节点 🚀", `a\u0000b`, 1), strings.Replace(change, "节点 🚀", `a\nb`, 1),
		strings.Replace(change, "节点 🚀", `a\rb`, 1), strings.Replace(change, "节点 🚀", `a\tb`, 1),
		strings.Replace(change, `"target":"节点 🚀"`, `"target":"a","target":"b"`, 1),
		strings.Replace(change, `"revision":`, `"revision":null,"revision":`, 1),
	}
	for _, request := range []string{status, change, resume} {
		bad = append(bad, request[:len(request)-1]+`,"pool":`+include+"}")
	}
	for _, op := range []string{"delay", "probe", "speed", "full", "recover", "standby", "guard", "repair", "primary", "manual", "resume-auto"} {
		bad = append(bad, strings.Replace(status, "status", op, 1))
	}
	for i, line := range bad {
		if result := server.Respond(t.Context(), []byte(line)); !reflect.DeepEqual(result, failure("请求无效")) {
			t.Fatalf("case %d returned unexpected response", i)
		}
	}
}

func TestReadOnly(t *testing.T) {
	calls := 0
	server := Server{ReadOnly: true, Handle: func(_ context.Context, r Request) (Reply, error) {
		calls++
		if r.Op != "status" {
			t.Fatal("read-only server dispatched a write")
		}
		return nil, nil
	}}
	for _, input := range []string{status, change, resume, setPool + include + "}", setProbes} {
		if got := server.Respond(t.Context(), []byte(input)); got["ok"] != (input == status) {
			t.Fatal("incorrect read-only behavior")
		}
	}
	if calls != 1 {
		t.Fatal("unexpected dispatch count")
	}
}

func TestErrorRedaction(t *testing.T) {
	safe := errors.New("状态已变化")
	for _, test := range []struct {
		cause error
		want  string
	}{
		{fmt.Errorf("private details: %w", safe), safe.Error()},
		{errors.New("private details"), unavailable},
		{fmt.Errorf("private details: %w", errors.New(safe.Error())), unavailable},
		{context.Canceled, unavailable},
	} {
		server := Server{SafeErrors: []error{nil, safe}, Handle: func(context.Context, Request) (Reply, error) {
			return Reply{"message": "private details", "fields": "private details"}, test.cause
		}}
		if got := server.Respond(t.Context(), []byte(status)); !reflect.DeepEqual(got, failure(test.want)) {
			t.Fatal("unexpected error disclosure")
		}
	}
	if got := (Server{}).Respond(t.Context(), []byte(status)); !reflect.DeepEqual(got, failure(unavailable)) {
		t.Fatal("a missing handler must fail closed")
	}
}

func TestStreamBoundariesAndOrdering(t *testing.T) {
	var out bytes.Buffer
	exact := setPool + include + "}"
	exact += strings.Repeat(" ", MaxRequest-1-len(exact))
	calls := 0
	server := Server{Handle: func(_ context.Context, r Request) (Reply, error) {
		if calls == 1 && bytes.Count(out.Bytes(), []byte{'\n'}) != 4 {
			t.Fatal("next request dispatched before prior replies")
		}
		calls++
		return Reply{"n": calls}, nil
	}}
	in := exact + "\n" + exact + " \n" + strings.Repeat("x", 3*MaxRequest) + change + "\n" + "bad\n" + resume + "\n"
	if err := server.Serve(t.Context(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("oversized suffix dispatched or stream lost synchronization")
	}
	for i, ok := range []bool{true, false, false, false, true} {
		line, err := out.ReadBytes('\n')
		var reply Reply
		if err != nil || json.Unmarshal(line, &reply) != nil || reply["ok"] != ok {
			t.Fatalf("unexpected result for frame %d", i)
		}
	}
	if out.Len() != 0 {
		t.Fatal("extra reply")
	}
	if err := server.Serve(t.Context(), strings.NewReader(change), &out); !errors.Is(err, io.ErrUnexpectedEOF) || calls != 2 || out.Len() != 0 {
		t.Fatal("unterminated command must never execute")
	}
	if got := server.Respond(t.Context(), []byte(exact+" ")); got["ok"] != false || calls != 2 {
		t.Fatal("unframed command exceeded the frame budget")
	}
}

func TestResponseBounds(t *testing.T) {
	exact := MaxReply - len(`{"data":"","ok":true,"v":1}`) - 1
	for _, test := range []struct {
		data any
		want int
	}{
		{strings.Repeat("a", exact), MaxReply},
		{strings.Repeat("a", exact+1), 0},
		{strings.Repeat("<", exact/2), 0}, // Escaped JSON is larger than the input.
		{make(chan int), 0},
	} {
		server := Server{Handle: func(context.Context, Request) (Reply, error) {
			return Reply{"data": test.data}, nil
		}}
		reply, encoded := server.response(t.Context(), []byte(status))
		if len(encoded) > MaxReply || encoded[len(encoded)-1] != '\n' {
			t.Fatal("frame exceeds maximum or is missing its delimiter")
		}
		if test.want != 0 {
			if len(encoded) != test.want || reply["ok"] != true {
				t.Fatal("maximum legal reply was rejected")
			}
		} else if !reflect.DeepEqual(reply, failure(unavailable)) || bytes.Contains(encoded, []byte("data")) {
			t.Fatal("failed to replace unencodable or oversized reply")
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(data []byte) (int, error) { return len(data) - 1, nil }

func TestShortWrite(t *testing.T) {
	err := (Server{}).Serve(t.Context(), strings.NewReader(status+"\n"), shortWriter{})
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("short write ignored")
	}
}

type deadlineConn struct {
	net.Conn
	read, write time.Duration
}

func (c *deadlineConn) SetReadDeadline(deadline time.Time) error {
	c.read = time.Until(deadline)
	return c.Conn.SetReadDeadline(deadline)
}

func (c *deadlineConn) SetWriteDeadline(deadline time.Time) error {
	c.write = time.Until(deadline)
	return c.Conn.SetWriteDeadline(deadline)
}

func TestOneRequestPerConnection(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()
	conn := &deadlineConn{Conn: peer}
	calls := 0
	s := Server{Handle: func(_ context.Context, r Request) (Reply, error) {
		calls++
		return nil, nil
	}}
	done := make(chan error, 1)
	go func() { done <- s.ServeConn(t.Context(), conn) }()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(client, status+"\n"+change+"\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(client).ReadString('\n')
	if err != nil || line != "{\"ok\":true,\"v\":1}\n" {
		t.Fatal("invalid socket reply", err)
	}
	if err := <-done; err != nil || calls != 1 {
		t.Fatal("server did not stop after first frame", err)
	}
	for _, d := range []time.Duration{conn.read, conn.write} {
		if d <= time.Second || d > 2*time.Second {
			t.Fatal("missing per-I/O deadline")
		}
	}
}

func TestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := Server{Handle: func(context.Context, Request) (Reply, error) {
		t.Fatal("dispatch after cancellation")
		return nil, nil
	}}
	if got := s.Respond(ctx, []byte(change)); got["ok"] != false {
		t.Fatal("canceled command reported success")
	}
	for _, conn := range []bool{false, true} {
		client, peer := net.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			if conn {
				done <- s.ServeConn(ctx, peer)
			} else {
				done <- s.Serve(ctx, peer, peer)
			}
		}()
		// The first byte has been read but the record is still incomplete.
		if _, err := client.Write([]byte{'{'}); err != nil {
			t.Fatal(err)
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal("unexpected cancellation result", err)
			}
		case <-time.After(time.Second):
			t.Fatal("canceled read did not unblock")
		}
		client.Close()
		peer.Close()
	}
}

func TestCancelStopsBufferedRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	s := Server{Handle: func(context.Context, Request) (Reply, error) {
		calls++
		cancel()
		return nil, nil
	}}
	var out bytes.Buffer
	err := s.Serve(ctx, strings.NewReader(status+"\n"+resume+"\n"), &out)
	if !errors.Is(err, context.Canceled) || calls != 1 || out.Len() != 0 {
		t.Fatal("cancellation did not stop the stream")
	}
}
