package backend

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestLegacyStateRoundTrip(t *testing.T) {
	fixture := []byte(`{"last_run":5000,"quality":{"x":{"at":5000,"ok":true,"peak_ms":50,"outcomes":[1]}},"isolation":{"x":{"at":5000,"level":3}},"history":{"x":[{"timestamp":5000,"median_ms":null,"raw_score":null,"success_rate":0}]},"blacklist":{"x":7000},"manual_override_until":7000,"observed_selections":{"a":"x"},"old_future":{"retained":true}}`)
	if path := os.Getenv("NODE_SANITIZED_STATE"); path != "" {
		var e error
		fixture, e = os.ReadFile(path)
		if e != nil {
			t.Fatal("cannot read sanitized fixture")
		}
	}
	d := t.TempDir()
	if e := os.WriteFile(d+"/source", fixture, 0600); e != nil {
		t.Fatal(e)
	}
	s, e := loadState(d + "/source")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.save(d + "/roundtrip"); e != nil {
		t.Fatal(e)
	}
	if os.Getenv("NODE_SANITIZED_STATE") == "" && (s.Sampling.LastFull != 5000 || s.Sampling.Nodes["x"].At != 5000) {
		t.Fatal("upgrade lost the previous sweep")
	}
	b, e := os.ReadFile(d + "/roundtrip")
	if e != nil {
		t.Fatal(e)
	}
	var x, y map[string]any
	if json.Unmarshal(fixture, &x) != nil || json.Unmarshal(b, &y) != nil {
		t.Fatal()
	}
	for k, v := range x {
		if !reflect.DeepEqual(v, y[k]) {
			t.Error("changed legacy field", k)
		}
	}
	t.Log("original keys", len(x), "null raw scores", bytes.Count(b, []byte(`"raw_score":null`)))
}
