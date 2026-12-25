//go:build linux && cgo && linuxservice

package backend

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLegacyImport(t *testing.T) {
	var b strings.Builder
	for j, msg := range []string{"INFO Current node: A", "INFO Switched all managed groups to validated node B", "INFO Standby retest confirmed the scheduled improvement", "INFO Current node: C", "unrelated text"} {
		_ = json.NewEncoder(&b).Encode(map[string]string{"_SYSTEMD_UNIT": scheduled, "_SYSTEMD_INVOCATION_ID": "demo", "__REALTIME_TIMESTAMP": string(rune(49+j)) + "000000", "MESSAGE": msg})
	}
	ev := parseLegacy(strings.NewReader(b.String()))
	if len(ev) != 1 || ev[0].Old != "A" || ev[0].New != "B" || ev[0].Kind != "复测优选" {
		t.Fatal(ev)
	}
}
