package backend

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"testing"

	"clash-node-autoselect/native/policy"
)

// Fixed synthetic inputs and expected decisions.
//
//go:embed testdata/decisions.jsonl
var simulatedDecisions []byte

func TestSimulatedDecisions(t *testing.T) {
	data := bytes.ReplaceAll(simulatedDecisions, []byte("\r\n"), []byte("\n"))
	if bytes.Count(data, []byte("\n")) != 400 || !bytes.HasSuffix(data, []byte("\n")) {
		t.Fatal("expected 400 synthetic decisions")
	}
	n := 0
	for line := range bytes.Lines(data) {
		n++
		var row struct {
			Origin, Action, Target, Reason string
			State                          *policy.State
			Samples                        Samples
		}
		if json.Unmarshal(line, &row) != nil || row.State == nil || len(row.Samples) != 3 ||
			row.Origin != "sim" {
			t.Fatalf("invalid replay data at line %d", n)
		}
		got := policy.Choose("A", row.Samples.results(), row.State, policy.Config{}, 10000, true)
		if got.Action != row.Action || got.Target != row.Target || got.Reason != row.Reason {
			t.Errorf("line %d: got %s %s (%s), want %s %s (%s)", n, got.Action, got.Target, got.Reason, row.Action, row.Target, row.Reason)
		}
	}
	t.Logf("replayed %d decisions", n)
}
