package watch

import (
	"container/list"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxLine     = 64 << 10
	maxPending  = 4096
	pendingTTL  = 900 * time.Second
	shortWindow = 300 * time.Second
	cooldown    = 60 * time.Second
)

var (
	header        = regexp.MustCompile(`^\[[^\]\r\n]{1,64}\]\s*\[([[:alnum:]_.:-]{1,128})\]\s*`)
	ginStatus     = regexp.MustCompile(`^(?:\[[^\]\r\n]{1,24}\]\s*)?\[gin_logger\.go:[0-9]+\]\s*([1-5][0-9]{2})\s*\|`)
	providerField = regexp.MustCompile(`\bprovider\s*=\s*["']?([a-z0-9_-]+)`)
	modelField    = regexp.MustCompile(`\bmodel\s*=\s*["']?([a-z0-9._-]+)`)
	httpCode      = regexp.MustCompile(`\b(?:status(?:[_ ]code)?|http(?:/[0-9.]+)?(?: status)?|code|err(?:or)?)\s*[:= ]\s*["']?([1-5][0-9]{2})\b`)
	chatHost      = regexp.MustCompile(`(?:^|[^a-z0-9._-])chatgpt\.com(?:$|[/:\s,"'])`)
	gemHost       = regexp.MustCompile(`(?:^|[^a-z0-9._-])cloudcode-pa\.googleapis\.com(?:$|[/:\s,"'])`)
	eofError      = regexp.MustCompile(`\beof\b`)
)

type candidate struct {
	kind      string
	stream    bool
	transport bool
}

func field(re *regexp.Regexp, message string) string {
	if m := re.FindStringSubmatch(message); m != nil {
		return m[1]
	}
	return ""
}

func containsAny(s string, phrases ...string) bool {
	for _, phrase := range phrases {
		if strings.Contains(s, phrase) {
			return true
		}
	}
	return false
}

func gateway(status int) bool {
	return status >= 502 && status <= 504 || status >= 520 && status <= 526
}

func inspectLine(message string) (candidate, bool) {
	const upstream = "upstream execution failed"
	const socket = "responses websocket: downstream_out"
	i := strings.Index(message, upstream)
	if i < 0 {
		if start := strings.Index(message, socket); start >= 0 && strings.Contains(message[start:], "event=error") {
			if strings.Contains(message[start:], "user location is not supported") {
				return candidate{kind: "location"}, true
			}
			return candidate{}, true
		}
		// Explicit retry success invalidates the previous failed attempt.
		return candidate{}, containsAny(message, "upstream execution succeeded", "upstream execution successful")
	}
	message = message[i+len(upstream):]
	provider, model := field(providerField, message), field(modelField, message)
	gemini := provider == "antigravity" && strings.HasPrefix(model, "gemini-")
	if gemini && strings.Contains(message, "user location is not supported") {
		return candidate{kind: "location"}, true
	}
	codex := provider == "codex" && (strings.HasPrefix(model, "gpt-") || chatHost.MatchString(message))
	if !gemini && !codex {
		return candidate{}, true
	}
	if containsAny(message, "quota", "rate limit", "rate_limit", "too many requests",
		"unauthorized", "forbidden", "authentication", "invalid", "permission denied",
		"context canceled", "context cancelled", "client disconnected", "insufficient balance") {
		return candidate{}, true
	}
	serverError := false
	for _, match := range httpCode.FindAllStringSubmatch(message, 16) {
		status, _ := strconv.Atoi(match[1])
		if status >= 400 && status < 500 {
			return candidate{}, true
		}
		serverError = serverError || gateway(status)
	}
	stream := containsAny(message, "unexpected eof", "stream disconnected", "bad record mac", "connection reset by peer")
	transport := stream || eofError.MatchString(message) || containsAny(message,
		"timeout", "timed out", "deadline exceeded", "connection refused", "connection reset",
		"network is unreachable", "no route to host", "no such host", "broken pipe",
		"tls handshake", "connection closed", "transport connection broken", "temporary failure in name resolution")
	if gemini && (transport || serverError && gemHost.MatchString(message)) {
		return candidate{kind: "gemini", transport: transport}, true
	}
	if codex && (transport || serverError) {
		return candidate{kind: "chatgpt", stream: stream, transport: transport}, true
	}
	return candidate{}, true
}

// Classify describes a single candidate. Only Feed confirms a final outcome
// and counts qualifying requests. Codex stream errors also target chatgpt.
func Classify(line string) string {
	if len(line) > maxLine {
		return ""
	}
	c, _ := inspectLine(strings.ToLower(line))
	return c.kind
}

type Signal struct {
	Kind      string
	RequestID string
	Count     int
}

type attempt struct {
	candidate
	id             string
	seen           time.Time
	transportTimes []time.Time
}

type evidence struct {
	at time.Time
	id string
}

type window struct {
	samples []evidence
	until   time.Time
}

func (w *window) record(now time.Time, id string, interval time.Duration, threshold int) int {
	if now.Before(w.until) {
		return 0
	}
	recent := w.samples[:0]
	for _, sample := range w.samples {
		if sample.id != id && now.Sub(sample.at) <= interval {
			recent = append(recent, sample)
		}
	}
	w.samples = append(recent, evidence{at: now, id: id})
	if len(w.samples) >= threshold {
		return len(w.samples)
	}
	return 0
}

func (w *window) reset(now time.Time, period time.Duration) {
	w.samples = nil
	w.until = now.Add(period)
}

// Correlator uses receipt time. It stores only IDs, times and classifications,
// never arbitrary log bodies. Its zero value is ready for concurrent use.
type Correlator struct {
	mu                             sync.Mutex
	pending                        map[string]*list.Element
	order                          list.List
	chat, gemini, location, stream window
	transport                      []time.Time
}

func NewCorrelator() *Correlator { return &Correlator{} }

func (c *Correlator) remove(el *list.Element) {
	delete(c.pending, el.Value.(*attempt).id)
	c.order.Remove(el)
}

func (c *Correlator) expire(now time.Time) {
	for el := c.order.Front(); el != nil; el = c.order.Front() {
		if now.Sub(el.Value.(*attempt).seen) < pendingTTL {
			break
		}
		c.remove(el)
	}
}

func (c *Correlator) remember(now time.Time, id string, next candidate) {
	if c.pending == nil {
		c.pending = make(map[string]*list.Element)
	}
	el := c.pending[id]
	if next.kind == "" {
		if el != nil {
			c.remove(el)
		}
		return
	}
	if el == nil {
		if len(c.pending) >= maxPending {
			c.remove(c.order.Front())
		}
		// Avoid retaining the complete line through a substring.
		id = strings.Clone(id)
		el = c.order.PushBack(&attempt{id: id})
		c.pending[id] = el
	}
	a := el.Value.(*attempt)
	if a.kind != next.kind || !next.transport {
		a.transportTimes = nil
	}
	a.candidate, a.seen = next, now
	if next.transport && next.kind == "chatgpt" {
		if len(a.transportTimes) >= 4 {
			a.transportTimes = a.transportTimes[1:]
		}
		a.transportTimes = append(a.transportTimes, now)
	}
	c.order.MoveToBack(el)
}

func (c *Correlator) finish(now time.Time, a *attempt, status int) []Signal {
	id := a.id
	if a.kind == "location" {
		if status == 400 && !now.Before(c.location.until) {
			c.location.reset(now, cooldown)
			return []Signal{{Kind: "location", RequestID: id, Count: 1}}
		}
		return nil
	}
	if status < 500 {
		return nil
	}
	if a.kind == "gemini" {
		if n := c.gemini.record(now, id, pendingTTL, 2); n > 0 {
			c.gemini.reset(now, cooldown)
			return []Signal{{Kind: "gemini", RequestID: id, Count: n}}
		}
		return nil
	}
	var out []Signal
	if !now.Before(c.chat.until) {
		n := c.chat.record(now, id, shortWindow, 2)
		recent := c.transport[:0]
		for _, t := range c.transport {
			if now.Sub(t) <= shortWindow {
				recent = append(recent, t)
			}
		}
		for _, t := range a.transportTimes {
			if now.Sub(t) <= shortWindow {
				recent = append(recent, t)
			}
		}
		c.transport = recent
		if n > 0 || len(recent) >= 4 {
			if n == 0 {
				n = len(recent)
			}
			out = append(out, Signal{Kind: "chatgpt", RequestID: id, Count: n})
			c.chat.reset(now, cooldown)
			c.transport = nil
		}
	}
	if a.stream {
		if n := c.stream.record(now, id, shortWindow, 3); n > 0 {
			out = append(out, Signal{Kind: "stream", RequestID: id, Count: n})
			c.stream.reset(now, shortWindow)
		}
	}
	return out
}

// Feed consumes one complete log line. An upstream error without a matching
// failed gin result cannot trigger a signal. Only the last attempt qualifies.
func (c *Correlator) Feed(now time.Time, line string) []Signal {
	if len(line) > maxLine {
		return nil
	}
	pos := header.FindStringSubmatchIndex(line)
	if pos == nil {
		return nil
	}
	id := line[pos[2]:pos[3]]
	if strings.Trim(id, "-") == "" {
		return nil
	}
	message := strings.ToLower(line[pos[1]:])
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire(now)
	if m := ginStatus.FindStringSubmatch(message); m != nil {
		if el := c.pending[id]; el != nil {
			a := el.Value.(*attempt)
			c.remove(el)
			status, _ := strconv.Atoi(m[1])
			return c.finish(now, a, status)
		}
		return nil
	}
	if next, relevant := inspectLine(message); relevant {
		c.remember(now, id, next)
	}
	return nil
}

// Flush discards unconfirmed attempts while the log is idle.
func (c *Correlator) Flush(now time.Time) []Signal {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire(now)
	return nil
}
