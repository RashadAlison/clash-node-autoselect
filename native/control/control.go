// Package control implements the v1 desktop protocol on trusted local transports.
// The caller authenticates peers and authorizes the transport before use.
package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxRequest = 8192
	MaxReply   = 2 << 20
	ioTimeout  = 2 * time.Second
)

type Request struct {
	V        int            `json:"v"`
	Op       string         `json:"op"`
	Target   string         `json:"target,omitempty"`
	Revision string         `json:"revision,omitempty"`
	Pool     *Pool          `json:"pool,omitempty"`
	Settings *ProbeSettings `json:"settings,omitempty"`
}

type ProbeSettings struct {
	DailyLimit      int `json:"daily_limit"`
	IntervalMinutes int `json:"interval_minutes"`
	StandbySeconds  int `json:"standby_seconds"`
	FullHours       int `json:"full_hours"`
}

func (p ProbeSettings) Valid() bool {
	return p.DailyLimit >= 0 && p.DailyLimit <= 1_000_000 &&
		p.IntervalMinutes >= 5 && p.IntervalMinutes <= 180 &&
		p.StandbySeconds >= 60 && p.StandbySeconds <= 180 &&
		p.FullHours >= 6 && p.FullHours <= 24
}

type ProbeStatus struct {
	Settings  ProbeSettings `json:"settings"`
	Day       string        `json:"day"`
	Scheduled int           `json:"scheduled"`
	Standby   int           `json:"standby"`
	Recovery  int           `json:"recovery"`
	Manual    int           `json:"manual"`
	LastFull  int64         `json:"last_full"`
	Deferred  int           `json:"deferred"`
}

type Pool struct {
	Mode       string   `json:"mode"`
	Names      []string `json:"names"`
	Regions    []string `json:"regions,omitempty"`
	Sources    []string `json:"sources,omitempty"`
	Keywords   []string `json:"keywords,omitempty"`
	Exceptions []string `json:"exceptions,omitempty"`
	MatchAll   bool     `json:"match_all,omitempty"`
}

type PoolMeta struct {
	Region string `json:"region"`
	Source string `json:"source"`
}

type PoolStatus struct {
	Pool
	Available []string   `json:"available"`
	Metadata  []PoolMeta `json:"metadata,omitempty"`
}

// ValidName checks a node name without changing the controller's spelling.
func ValidName(name string) bool {
	// Reject replacement characters from malformed UTF-16 escapes as well.
	return strings.TrimSpace(name) != "" && utf8.ValidString(name) &&
		!strings.ContainsRune(name, utf8.RuneError) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func validNames(names []string, keywords bool) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if !ValidName(name) {
			return false
		}
		if keywords {
			if name != strings.TrimSpace(name) {
				return false
			}
			name = strings.ToLower(name)
		}
		if seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func validRegion(s string) bool {
	return len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z'
}

func (p Pool) Valid() bool {
	if p.Names == nil {
		return false
	}
	conditions := len(p.Names) + len(p.Regions) + len(p.Sources) + len(p.Keywords)
	if p.Mode == "all" {
		return conditions == 0 && len(p.Exceptions) == 0 && !p.MatchAll
	}
	if (p.Mode != "include" && p.Mode != "exclude") || conditions == 0 {
		return false
	}
	for _, region := range p.Regions {
		if !validRegion(region) {
			return false
		}
	}
	return validNames(p.Names, false) && validNames(p.Regions, false) && validNames(p.Sources, false) &&
		validNames(p.Keywords, true) && validNames(p.Exceptions, false)
}

// Decode exact keys once each. JSON null is not an absent optional field.
func decodeFields(data []byte, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	for d.More() {
		key, err := d.Token()
		k, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || fields[k] == nil || d.Decode(&value) != nil ||
			bytes.Equal(value, []byte("null")) || json.Unmarshal(value, fields[k]) != nil {
			return false
		}
		delete(fields, k)
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}')
}

func (p *ProbeSettings) UnmarshalJSON(data []byte) error {
	var settings ProbeSettings
	fields := map[string]any{
		"daily_limit": &settings.DailyLimit, "interval_minutes": &settings.IntervalMinutes,
		"standby_seconds": &settings.StandbySeconds, "full_hours": &settings.FullHours,
	}
	if !decodeFields(data, fields) || len(fields) != 0 || !settings.Valid() {
		return errors.New("invalid probe settings")
	}
	*p = settings
	return nil
}

func (p *ProbeStatus) UnmarshalJSON(data []byte) error {
	var status ProbeStatus
	fields := map[string]any{
		"settings": &status.Settings, "day": &status.Day, "scheduled": &status.Scheduled,
		"standby": &status.Standby, "recovery": &status.Recovery, "manual": &status.Manual,
		"last_full": &status.LastFull, "deferred": &status.Deferred,
	}
	if !decodeFields(data, fields) || len(fields) != 0 || status.Scheduled < 0 || status.Standby < 0 ||
		status.Recovery < 0 || status.Manual < 0 || status.LastFull < 0 || status.Deferred < 0 {
		return errors.New("invalid probe status")
	}
	if _, err := time.Parse(time.DateOnly, status.Day); err != nil {
		return errors.New("invalid probe day")
	}
	*p = status
	return nil
}

func (p *Pool) fields() map[string]any {
	return map[string]any{
		"mode": &p.Mode, "names": &p.Names, "regions": &p.Regions, "sources": &p.Sources,
		"keywords": &p.Keywords, "exceptions": &p.Exceptions, "match_all": &p.MatchAll,
	}
}

func (p *Pool) UnmarshalJSON(data []byte) error {
	var pool Pool
	if !decodeFields(data, pool.fields()) || !pool.Valid() {
		return errors.New("invalid candidate pool")
	}
	*p = pool
	return nil
}

func (m *PoolMeta) UnmarshalJSON(data []byte) error {
	var meta PoolMeta
	fields := map[string]any{"region": &meta.Region, "source": &meta.Source}
	if !decodeFields(data, fields) || len(fields) != 0 || !validRegion(meta.Region) ||
		(meta.Source != "" && !ValidName(meta.Source)) {
		return errors.New("invalid pool metadata")
	}
	*m = meta
	return nil
}

func (s *PoolStatus) UnmarshalJSON(data []byte) error {
	var status PoolStatus
	fields := status.Pool.fields()
	fields["available"], fields["metadata"] = &status.Available, &status.Metadata
	if !decodeFields(data, fields) || !status.Valid() || status.Available == nil || !validNames(status.Available, false) ||
		(status.Metadata != nil && len(status.Metadata) != len(status.Available)) {
		return errors.New("invalid pool status")
	}
	*s = status
	return nil
}

type Reply = map[string]any

// Handler returns public fields only. On error all fields are discarded.
type Handler func(context.Context, Request) (Reply, error)

type Server struct {
	Handle   Handler
	ReadOnly bool
	// Only the text of a matching sentinel is safe to show, never a wrapped error.
	SafeErrors []error
}

// The frame budget includes LF. Respond also accepts one unframed JSON record.
func parse(line []byte) (Request, bool) {
	var r Request
	if len(line) > MaxRequest || !utf8.Valid(line) {
		return r, false
	}
	if payload, ok := bytes.CutSuffix(line, []byte{'\n'}); ok {
		line = bytes.TrimSuffix(payload, []byte{'\r'})
	} else if len(line) == MaxRequest {
		return r, false
	}
	if bytes.IndexAny(line, "\r\n") >= 0 {
		return r, false
	}

	// Decode the object token by token. Struct decoding accepts case aliases,
	// duplicate keys, and null values for scalar fields.
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return r, false
	}
	seen := make(map[string]bool, 4)
	for d.More() {
		key, err := d.Token()
		k, ok := key.(string)
		if err != nil || !ok || seen[k] {
			return r, false
		}
		seen[k] = true
		switch k {
		case "pool":
			r.Pool = new(Pool)
			if d.Decode(r.Pool) != nil {
				return r, false
			}
			continue
		case "settings":
			r.Settings = new(ProbeSettings)
			if d.Decode(r.Settings) != nil {
				return r, false
			}
			continue
		}
		value, err := d.Token()
		if err != nil {
			return r, false
		}
		if k == "v" {
			if value != json.Number("1") {
				return r, false
			}
			r.V = 1
			continue
		}
		text, ok := value.(string)
		if !ok {
			return r, false
		}
		switch k {
		case "op":
			r.Op = text
		case "target":
			if !ValidName(text) {
				return r, false
			}
			r.Target = text
		case "revision":
			if len(text) != 64 {
				return r, false
			}
			if _, err := hex.DecodeString(text); err != nil {
				return r, false
			}
			r.Revision = text
		default:
			return r, false
		}
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') || r.V != 1 {
		return r, false
	}
	if _, err := d.Token(); err != io.EOF {
		return r, false
	}
	if (r.Op == "set_pool") != seen["pool"] || (r.Op == "set_probes") != seen["settings"] {
		return r, false
	}
	switch r.Op {
	case "status":
		return r, !seen["target"] && !seen["revision"]
	case "switch":
		return r, seen["target"] && seen["revision"]
	case "resume", "set_pool", "set_probes":
		return r, !seen["target"] && seen["revision"]
	}
	return r, false
}

const unavailable = "服务暂时不可用，请刷新并核对实际选择"

func failure(message string) Reply {
	return Reply{"v": 1, "ok": false, "message": message}
}

func (s Server) dispatch(ctx context.Context, line []byte) Reply {
	r, valid := parse(line)
	if !valid || s.ReadOnly && r.Op != "status" {
		return failure("请求无效")
	}
	if s.Handle == nil || ctx.Err() != nil {
		return failure(unavailable)
	}
	fields, err := s.Handle(ctx, r)
	if ctx.Err() != nil {
		return failure(unavailable)
	}
	if err != nil {
		for _, safe := range s.SafeErrors {
			if safe != nil && errors.Is(err, safe) {
				return failure(safe.Error())
			}
		}
		return failure(unavailable)
	}
	result := make(Reply, len(fields)+2)
	for k, v := range fields {
		result[k] = v
	}
	result["v"], result["ok"] = 1, true
	return result
}

func (s Server) response(ctx context.Context, line []byte) (Reply, []byte) {
	reply := s.dispatch(ctx, line)
	data, err := json.Marshal(reply)
	if err != nil || len(data)+1 > MaxReply {
		reply = failure(unavailable)
		data, _ = json.Marshal(reply)
	}
	return reply, append(data, '\n')
}

// Respond processes a single v1 request without performing any transport I/O.
func (s Server) Respond(ctx context.Context, line []byte) Reply {
	reply, _ := s.response(ctx, line)
	return reply
}

func writeFrame(ctx context.Context, out io.Writer, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := out.Write(data)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

// readFrame drains an oversized record in bounded chunks. The empty result
// becomes one invalid request, so its suffix cannot be executed as a command.
func readFrame(ctx context.Context, reader *bufio.Reader) ([]byte, error) {
	line, err := reader.ReadSlice('\n')
	if err == nil || err == io.EOF && len(line) == 0 {
		return line, err
	}
	for err == bufio.ErrBufferFull {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		_, err = reader.ReadSlice('\n')
	}
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return nil, err
}

// Serve exchanges newline-terminated JSON records serially on a trusted pipe.
// Cancellation closes closable pipe endpoints to unblock outstanding I/O.
// Other readers and writers must arrange to unblock on cancellation themselves.
func (s Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	stop := context.AfterFunc(ctx, func() {
		if c, ok := in.(io.Closer); ok {
			_ = c.Close()
		}
		if c, ok := out.(io.Closer); ok {
			_ = c.Close()
		}
	})
	defer stop()
	reader := bufio.NewReaderSize(in, MaxRequest)
	for ctx.Err() == nil {
		line, err := readFrame(ctx, reader)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		_, data := s.response(ctx, line)
		if err = writeFrame(ctx, out, data); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// ServeConn serves one request from an authenticated peer. The caller closes c.
// Reading and writing have separate deadlines, excluding the handler's runtime.
func (s Server) ServeConn(ctx context.Context, c net.Conn) error {
	if err := c.SetReadDeadline(time.Now().Add(ioTimeout)); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Now()) })
	defer stop()
	line, err := bufio.NewReaderSize(c, MaxRequest).ReadSlice('\n')
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	_, data := s.response(ctx, line)
	if err = c.SetWriteDeadline(time.Now().Add(ioTimeout)); err != nil {
		return err
	}
	return writeFrame(ctx, c, data)
}
