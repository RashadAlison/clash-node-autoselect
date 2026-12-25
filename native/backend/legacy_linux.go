//go:build linux && cgo && linuxservice

package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const scheduled = "clash-node-autoselect.service"
const recovered = "clash-node-autoselect-recover.service"

var prefix = regexp.MustCompile(`^(?:\d{4}-\d\d-\d\d \d\d:\d\d:\d\d[,.]\d+ )?(?:INFO|WARNING) `)

func parseLegacy(r io.Reader) []Event {
	type record struct {
		at  int64
		msg string
	}
	groups := map[string][]record{}
	var out []Event
	sc := bufio.NewScanner(io.LimitReader(r, 8<<20))
	for sc.Scan() {
		var x map[string]string
		if json.Unmarshal(sc.Bytes(), &x) != nil {
			continue
		}
		unit, id := x["_SYSTEMD_UNIT"], x["_SYSTEMD_INVOCATION_ID"]
		stamp, err := strconv.ParseInt(x["__REALTIME_TIMESTAMP"], 10, 64)
		if id == "" || err != nil || unit != scheduled && unit != recovered {
			continue
		}
		msg := prefix.ReplaceAllString(x["MESSAGE"], "")
		if strings.ContainsAny(msg, "\r\n") || len(msg) > 2048 {
			continue
		}
		key := unit + "|" + id
		groups[key] = append(groups[key], record{stamp, msg})
	}
	for key, rows := range groups {
		slices.SortStableFunc(rows, func(a, b record) int {
			if a.at < b.at {
				return -1
			}
			if a.at > b.at {
				return 1
			}
			return 0
		})
		old := ""
		kind := "定时优选"
		if strings.HasPrefix(key, recovered+"|") {
			kind = "自动恢复"
		}
		last := -1
		for _, row := range rows {
			if n, ok := strings.CutPrefix(row.msg, "Current node: "); ok {
				old = n
				continue
			}
			if strings.HasPrefix(row.msg, "Active recovery triggered: ") {
				_, s, ok := strings.Cut(row.msg, " current=")
				if n, _, end := strings.Cut(s, " candidates="); ok && end {
					old = n
				}
			}
			if n, ok := strings.CutPrefix(row.msg, "Switched all managed groups to validated node "); ok && n != "" {
				out = append(out, Event{row.at / 1000000, old, n, kind, "旧版本记录", "成功"})
				last = len(out) - 1
				old = n
			}
			if row.msg == "Standby retest confirmed the scheduled improvement" && last >= 0 {
				out[last].Kind = "复测优选"
			}
		}
	}
	return out
}
func (a *Agent) importHistory(ctx context.Context) error {
	s, e := loadState(a.c.State)
	if e != nil {
		return e
	}
	// Reuse the saved route until the first live inventory confirms or replaces it.
	a.line.observe(a.line.token(), Inventory{Current: s.Current, Choices: s.Observed})
	events := manualHistory(s)
	// A shadow instance must never read the installed service's journal.
	if a.readOnly {
		return a.store.append(events, nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/journalctl", "-q", "--no-pager", "--since=-7d", "-o", "json", "--output-fields=MESSAGE,_SYSTEMD_UNIT,_SYSTEMD_INVOCATION_ID", "--grep=Current node: |Active recovery triggered:|Switched all managed groups to validated node |Standby retest confirmed", "_SYSTEMD_UNIT="+scheduled, "+", "_SYSTEMD_UNIT="+recovered)
	if r, err := cmd.StdoutPipe(); err == nil && cmd.Start() == nil {
		rows := parseLegacy(r)
		r.Close()
		if cmd.Wait() == nil {
			events = append(events, rows...)
		}
	}
	return a.store.append(events, nil)
}
