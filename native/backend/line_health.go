package backend

import (
	"context"
	"maps"
	"sync"
	"time"
)

// The display consumes existing checks. Nothing here starts a probe, changes a
// selection, persists a sample or feeds the policy and recovery state machines.
const (
	lineTTL       = 45 * time.Second
	sampleWarning = 10 * time.Minute
)

type lineReport struct {
	State  string `json:"state"`
	Node   string `json:"node"`
	At     int64  `json:"at"`
	Reason string `json:"reason"`
}

type lineHealth struct {
	mu         sync.Mutex
	generation uint64
	changing   bool
	node       string
	choices    map[string]string
	checked    time.Time
	result     string
}

func (h *lineHealth) token() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.generation
}

func (h *lineHealth) resetLocked(node string, choices map[string]string) {
	h.generation++
	h.node, h.choices = node, maps.Clone(choices)
	h.result, h.checked = "", time.Time{}
}

// Bind to the managed selection, not to a candidate list that can change
// during subscription refresh. Discard inventories predating a newer route.
func (h *lineHealth) observe(token uint64, i Inventory) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.changing && token == h.generation && (i.Current != h.node || !maps.Equal(h.choices, i.Choices)) {
		h.resetLocked(i.Current, i.Choices)
	}
}

func (a *Agent) inventory(ctx context.Context) (Inventory, error) {
	token := a.line.token()
	i, err := a.m.Inventory(ctx)
	if err == nil {
		a.line.observe(token, i)
	}
	return i, err
}

// Switching may temporarily split groups. A check crossing either edge of
// the transaction cannot be attributed even if the original node is restored.
func (h *lineHealth) transition(active bool, i Inventory) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.changing = active
	h.resetLocked(i.Current, i.Choices)
}

func (h *lineHealth) invalidate() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.checked.IsZero() || h.node != "" {
		h.resetLocked("", nil)
	}
}

func (h *lineHealth) record(token uint64, start time.Time, end time.Time, result string, confirmed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.changing || token != h.generation || h.node == "" || start.Before(h.checked) || end.Before(start) {
		return
	}
	if result == "network" && end.Sub(h.checked) <= lineTTL && (h.result == "down" || (confirmed && h.result == "network")) {
		result = "down"
	}
	h.result, h.checked = result, end
}

// The fast monitor supplies the ordinary observation. A network error is
// confirmed only by the existing recovery recheck, never by a delay sample.
func (a *Agent) checkLine(ctx context.Context, m lineChecker, fast, confirm bool) string {
	token, start := a.line.token(), time.Now()
	value := m.Validate(ctx, "", false, fast)
	if ctx.Err() == nil {
		a.line.record(token, start, time.Now(), value, confirm)
	}
	return value
}

func (h *lineHealth) report(i Inventory, now time.Time, failedAt int64, online, monitoring bool) lineReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := lineReport{Node: i.Current}
	switch {
	case !online:
		r.State, r.Reason = "offline", "物理网络离线，暂停出口检查"
	case !monitoring:
		r.State, r.Reason = "paused", "后台监测已暂停"
	case h.changing || h.node != i.Current || !maps.Equal(h.choices, i.Choices) || h.checked.IsZero():
		r.State, r.Reason = "unknown", "等待当前线路的出口检查"
	default:
		r.At = h.checked.Unix()
		switch {
		case now.Before(h.checked) || now.Sub(h.checked) > lineTTL || now.Unix() < r.At:
			r.State, r.Reason = "stale", "最近的出口检查已过期"
		case h.result == "success" && failedAt > 0 && failedAt <= now.Unix() && now.Unix()-failedAt <= int64(sampleWarning/time.Second):
			r.State, r.Reason = "degraded", "出口检查通过，近 10 分钟有节点探测失败"
		case h.result == "success":
			r.State, r.Reason = "normal", "主线路出口检查通过"
		case h.result == "network":
			r.State, r.Reason = "checking", "出口检查遇到网络异常，等待复核"
		case h.result == "down":
			r.State, r.Reason = "down", "出口复核仍然失败，后台正在处理"
		case h.result == "auth":
			r.State, r.Reason = "inconclusive", "服务拒绝认证，无法判断网络状态"
		case h.result == "rate_limit":
			r.State, r.Reason = "inconclusive", "服务限流，无法判断网络状态"
		case h.result == "upstream":
			r.State, r.Reason = "inconclusive", "上游服务异常，无法判断网络状态"
		default:
			r.State, r.Reason = "inconclusive", "出口检查结果不足以判断网络状态"
		}
	}
	return r
}
