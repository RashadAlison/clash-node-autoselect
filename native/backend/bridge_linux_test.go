package backend

import (
	"bufio"
	"bytes"
	"clash-node-autoselect/native/control"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

const bridgeStatusRequest = `{"v":1,"op":"status"}`

func bridgeListener(t *testing.T) (string, *net.UnixListener) {
	t.Helper()
	dir, err := os.MkdirTemp("", "nb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := dir + "/test.sock"
	l, err := listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return path, l
}

func exchangeDesktop(t *testing.T, path string, manage bool, lines ...string) []reply {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out bytes.Buffer
	if err := bridge(ctx, path, manage, in, &out); err != nil {
		t.Fatal(err)
	}
	replies := make([]reply, len(lines))
	for i := range replies {
		line, err := out.ReadBytes('\n')
		if err != nil || json.Unmarshal(line, &replies[i]) != nil || replies[i]["v"] != float64(1) {
			t.Fatalf("invalid response %d", i)
		}
	}
	if out.Len() != 0 {
		t.Fatal("extra response")
	}
	return replies
}

func TestBridgeExistingService(t *testing.T) {
	a, f := makeTest(t)
	f.p["C"].Provider = "demo"
	a.schedule = &probeSchedule{reset: make(chan struct{}, 1)}
	a.schedule.update(mustState(t, a).settings())
	path, l := bridgeListener(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.serve(ctx, l) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	status := exchangeDesktop(t, path, false, bridgeStatusRequest)[0]
	rev, ok := status["revision"].(string)
	if !ok || len(rev) != 64 || status["current"] != "A" || status["ok"] != true {
		t.Fatal("missing initial service state")
	}
	change := `{"v":1,"op":"switch","target":"B","revision":"` + rev + `"}`
	resume := `{"v":1,"op":"resume","revision":"` + rev + `"}`
	read := exchangeDesktop(t, path, false, change, resume, bridgeStatusRequest)
	if read[0]["ok"] != false || read[1]["ok"] != false || read[2]["current"] != "A" {
		t.Fatal("default access allowed a change")
	}
	write := exchangeDesktop(t, path, true, `{"v":1,"op":"full"}`, `{"v":1,"op":"status","op":"switch"}`,
		change, resume, bridgeStatusRequest)
	if write[0]["ok"] != false || write[1]["ok"] != false || write[2]["ok"] != true ||
		write[3]["ok"] != false || write[3]["message"] != changed.Error() || write[4]["current"] != "B" {
		t.Fatal("management command or revision enforcement failed")
	}
	next, ok := write[4]["revision"].(string)
	if !ok || next == rev {
		t.Fatal("revision did not advance")
	}
	end := exchangeDesktop(t, path, true, strings.Replace(resume, rev, next, 1), bridgeStatusRequest)
	if end[0]["ok"] != true || end[1]["until"] != float64(0) || end[1]["current"] != "B" {
		t.Fatal("resume failed or changed the live choice")
	}
	edit := `{"v":1,"op":"set_pool","revision":"` + end[1]["revision"].(string) + `","pool":` +
		`{"mode":"exclude","names":[],"regions":["ZZ"],"sources":["demo"],"keywords":["c"],"exceptions":["A"],"match_all":true}}`
	if status["monitoring"] != true || exchangeDesktop(t, path, false, edit)[0]["ok"] != false {
		t.Fatal("active monitoring must not grant write access to a read-only bridge")
	}
	updated := exchangeDesktop(t, path, true, edit, bridgeStatusRequest)
	pool, _ := updated[1]["pool"].(map[string]any)
	available, _ := pool["available"].([]any)
	metadata, _ := pool["metadata"].([]any)
	nodes, _ := updated[1]["nodes"].([]any)
	if updated[0]["ok"] != true || pool["mode"] != "exclude" || pool["match_all"] != true ||
		len(available) != 3 || len(metadata) != 3 || len(nodes) != 2 {
		t.Fatal("pool change did not round trip through the bridge")
	}
	last, _ := metadata[2].(map[string]any)
	if available[2] != "C" || last["source"] != "demo" || last["region"] != "ZZ" {
		t.Fatal("metadata does not match the complete candidate order")
	}
	settings := `{"v":1,"op":"set_probes","revision":"` + updated[1]["revision"].(string) +
		`","settings":{"daily_limit":0,"interval_minutes":45,"standby_seconds":90,"full_hours":12}}`
	result := exchangeDesktop(t, path, true, settings, bridgeStatusRequest)
	if result[0]["ok"] != true || result[1]["revision"] == updated[1]["revision"] ||
		a.schedule.current.Load().IntervalMinutes != 45 || len(a.schedule.reset) != 1 || f.calls.Load() != 4 {
		t.Fatal("probe settings did not reach the live scheduler")
	}
}

func TestBridgeRejectsUnsafeResponses(t *testing.T) {
	path, l := bridgeListener(t)
	rev := strings.Repeat("a", 64)
	good := `{"v":1,"ok":true,"revision":"` + rev + `"`
	if legacy, err := desktopReply("status", []byte(good+"}")); err != nil || legacy["pool"] != nil || legacy["probes"] != nil {
		t.Fatal("older services may omit pool and probes")
	}
	usage := control.ProbeStatus{Day: "2000-01-01", Scheduled: 2, Standby: 1, Deferred: 2,
		Settings: control.ProbeSettings{IntervalMinutes: 30, StandbySeconds: 120, FullHours: 12}}
	sample, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	withProbes := good + `,"probes":` + string(sample) + "}"
	parsed, err := desktopReply("status", []byte(withProbes))
	probes, _ := parsed["probes"].(*control.ProbeStatus)
	if err != nil || probes == nil || probes.Settings.IntervalMinutes != 30 || probes.Scheduled != 2 || probes.Deferred != 2 {
		t.Fatal("probe status did not survive the bridge")
	}
	withPool := good + `,"pool":{"mode":"include","names":[],"regions":["ZZ"],"available":["A","B"]`
	if _, err := desktopReply("status", []byte(withPool+"}}")); err != nil {
		t.Fatal("older services may omit metadata")
	}
	meta := withPool + `,"metadata":`
	first := `[{"region":"US","source":"demo"},`
	result, err := desktopReply("status", []byte(meta+first+`{"region":"ZZ","source":""}]}}`))
	pool, _ := result["pool"].(*control.PoolStatus)
	if err != nil || pool == nil || len(pool.Metadata) != 2 || pool.Metadata[0].Source != "demo" ||
		pool.Metadata[1].Region != "ZZ" || pool.Metadata[1].Source != "" {
		t.Fatal("ordered pool metadata did not survive the bridge")
	}
	detail, _ := json.Marshal("private details")
	cases := []string{
		`{"v":1,"ok":false,"message":"private details"}`,
		good + `,"message":"private details"}`,
		good + `,"extra":"private details"}`,
		good + `,"nodes":[{"name":"N","extra":"private details"}]}`,
		good + `,"pool":{"mode":"all","names":[],"available":[],"extra":"private details"}}`,
		good + `,"pool":{"mode":"all","names":[],"available":["A"],"available":[]}}`,
		good + `,"pool":{"mode":"all","names":[]}}`,
		good + `,"pool":{"mode":"all","names":[],"available":["A","A"]}}`,
		good + `,"pool":null}`,
		good + `,"probes":null}`,
		strings.Replace(withProbes, `"manual":0,`, "", 1),
		strings.Replace(withProbes, `"manual":0`, `"secret":`+string(detail)+`,"manual":0`, 1),
		strings.Replace(withProbes, "2000-01-01", "2000-02-31", 1),
		strings.Replace(withProbes, `"deferred":2`, `"deferred":-1`, 1),
		meta + `null}}`, meta + `[{"region":"US","source":""}]}}`,
		meta + first + `null]}}`, meta + first + `{"region":"ZZ"}]}}`,
		meta + first + `{"region":"ZZ","source":null}]}}`, meta + first + `{"region":"US","Source":"demo"}]}}`,
		meta + first + `{"region":"ZZ","source":"","\u0073ource":"private details"}]}}`,
		meta + first + `{"region":"ZZ","source":"","extra":"private details"}]}}`,
		meta + first + `{"region":"us","source":""}]}}`, meta + first + `{"region":"ZZ","source":"a\nb"}]}}`,
		good + `,"v":2}`,
		good + `,"ok":false,"ok":true}`,
		good + `}{}`,
		`{"v":1,"ok":true,"revision":"bad"}`,
		`{"v":2,"ok":true,"revision":"` + rev + `"}`,
		`{"v":1,"ok":"true"}`,
		good + `,"current":"` + "\xff" + `"}`,
		good + `,"current":"` + strings.Repeat("a", control.MaxReply) + `"}`,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_ = l.SetDeadline(time.Now().Add(10 * time.Second))
	done := make(chan error, 1)
	go func() {
		for _, data := range cases {
			c, err := l.AcceptUnix()
			if err != nil {
				done <- err
				return
			}
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil || line != bridgeStatusRequest+"\n" {
				c.Close()
				done <- errors.New("request was not canonicalized")
				return
			}
			_, _ = io.WriteString(c, data+"\n")
			c.Close()
		}
		done <- nil
	}()
	var out bytes.Buffer
	in := strings.NewReader(strings.Repeat("  {\"op\":\"status\",\"v\":1}\n", len(cases)))
	if err := bridge(ctx, path, false, in, &out); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "private details") || bytes.Count(out.Bytes(), []byte(`"ok":false`)) != len(cases) {
		t.Fatal("unsafe reply or secret escaped the bridge")
	}
}

func TestBridgeConnectionFailureAndCancellation(t *testing.T) {
	path, l := bridgeListener(t)
	if result := exchangeDesktop(t, path+"-absent", false, bridgeStatusRequest)[0]; result["ok"] != false ||
		strings.Contains(result["message"].(string), path) {
		t.Fatal("socket error not redacted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bridge(ctx, path, false, strings.NewReader(bridgeStatusRequest+"\n"), io.Discard) }()
	_ = l.SetDeadline(time.Now().Add(2 * time.Second))
	c, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err = bufio.NewReader(c).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancellation not propagated")
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not interrupt socket read")
	}
}
