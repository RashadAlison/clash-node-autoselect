package main

import (
	"bytes"
	"encoding/json"
	"io"
)

// Reject unexpected fields, duplicate keys and overrides of public defaults.
func publicExample(name string, data []byte) bool {
	want := map[string]any{
		"controller_url": "http://127.0.0.1:9097", "mixed_proxy": "http://127.0.0.1:7897",
		"groups": []any{}, "selection_mode": "linked", "skip_unpinned_codex_canary": true,
	}
	if name == "config.example.json" {
		want["clash_config"] = "~/.local/share/io.github.clash-verge-rev.clash-verge-rev/clash-verge.yaml"
		want["cpa_base_url"] = "http://127.0.0.1:8317/v1"
		want["cpa_api_key_file"] = "~/.config/clash-node-autoselect/cpa-api-key"
		want["cpa_auth_dir"] = "~/.config/cli-proxy-api/auths"
		want["cpa_log_file"] = "~/.local/state/cli-proxy-api/main.log"
		want["chatgpt_canary_model"] = "example-model"
		want["exit_pool"] = []any{}
		want["primary_codex_canary"] = nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return false
		}
		value, exists := want[key]
		var raw json.RawMessage
		if !exists || dec.Decode(&raw) != nil {
			return false
		}
		expected, _ := json.Marshal(value)
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil || !bytes.Equal(compact.Bytes(), expected) {
			return false
		}
		delete(want, key)
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return len(want) == 0 && err == io.EOF
}
