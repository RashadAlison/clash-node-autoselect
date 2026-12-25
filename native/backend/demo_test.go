package backend

import (
	"bytes"
	"clash-node-autoselect/native/control"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type demoReply struct {
	V                          int
	OK                         bool
	Current, Revision, Message string
	Until                      int64
	Decision                   struct{ Action, Target string }
	Events                     []Event
	Nodes                      []struct {
		Name    string
		Samples []int
	}
}

func TestDemoPipe(t *testing.T) {
	root := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, root)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	input, requests := io.Pipe()
	replies, output := io.Pipe()
	defer requests.Close()
	defer replies.Close()
	done := make(chan error, 1)
	go func() {
		err := RunDemo(ctx, input, output)
		input.CloseWithError(err)
		output.CloseWithError(err)
		done <- err
	}()
	encode, decode := json.NewEncoder(requests), json.NewDecoder(replies)
	call := func(op, target, rev string, wantErr error) demoReply {
		t.Helper()
		if err := encode.Encode(control.Request{V: 1, Op: op, Target: target, Revision: rev}); err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		if err := decode.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("node-demo-")) || bytes.Contains(raw, []byte("controller.key")) {
			t.Fatal("demo response exposed a private path")
		}
		var r demoReply
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if r.V != 1 || r.OK != (wantErr == nil) || wantErr != nil && r.Message != wantErr.Error() {
			t.Fatalf("unexpected %s response: ok=%t message=%q", op, r.OK, r.Message)
		}
		return r
	}
	status := func() demoReply { return call("status", "", "", nil) }
	start := status()
	if start.Current != "JP Demo" || len(start.Revision) != 64 || start.Until != 0 ||
		start.Decision.Action != "hold" || start.Decision.Target != start.Current || len(start.Events) != 0 {
		t.Fatal("missing initial selection or automatic decision")
	}
	var names []string
	for _, node := range start.Nodes {
		names = append(names, node.Name)
		if len(node.Samples) == 0 || node.Samples[0] <= 0 {
			t.Fatal("missing simulated samples")
		}
	}
	if !slices.Equal(names, []string{"JP Demo", "SG Demo", "US Demo"}) {
		t.Fatalf("unexpected candidates: %v", names)
	}
	call("switch", "SG Demo", start.Revision, nil)
	manual := status()
	if manual.Current != "SG Demo" || manual.Until <= time.Now().Unix() || manual.Revision == start.Revision ||
		len(manual.Events) != 1 || manual.Events[0].Result != "成功" {
		t.Fatal("manual switch not reflected in state and event history")
	}
	call("switch", "JP Demo", start.Revision, changed)
	call("resume", "", start.Revision, changed)
	call("switch", "US Demo", manual.Revision, rejected)
	restored := status()
	if restored.Current != manual.Current || restored.Until != manual.Until || restored.Revision != manual.Revision ||
		len(restored.Events) != 2 || restored.Events[0].Old != "SG Demo" ||
		restored.Events[0].New != "US Demo" || restored.Events[0].Result != "已回退" {
		t.Fatal("failed route did not roll back to the protected selection")
	}
	dirs, err := os.ReadDir(root)
	if err != nil || len(dirs) != 1 {
		t.Fatal("expected one isolated session directory")
	}
	c := desktopDefaults(filepath.Join(root, dirs[0].Name()))
	var snapshot map[string]string
	b, err := os.ReadFile(c.Selections)
	if err != nil || json.Unmarshal(b, &snapshot) != nil || snapshot["Demo"] != manual.Current || exists(c.State+".transition") {
		t.Fatal("rollback did not durably restore the snapshot and clear the journal")
	}
	call("resume", "", restored.Revision, nil)
	auto := status()
	if auto.Until != 0 || auto.Current != manual.Current || auto.Revision == restored.Revision {
		t.Fatal("resume did not release the manual hold in place")
	}
	requests.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatal("demo left session files after EOF")
	}
}

func TestDemoCancelIdlePipe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	in, client := io.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		err := RunDemo(ctx, in, io.Discard)
		in.CloseWithError(err)
		done <- err
	}()
	// A partial frame keeps Serve waiting for input and proves it has started.
	if _, err := io.WriteString(client, "{"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("demo did not stop on cancellation")
	}
}
