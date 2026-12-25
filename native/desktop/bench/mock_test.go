//go:build linux && cgo && desktopbench

package bench

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"strings"
	"sync"
	"time"
)

type object = map[string]any

type request struct {
	at time.Time
	op string
}

type mock struct {
	sync.Mutex
	now        int64
	nodes      []object
	data       object
	log        []request
	committed  bool
	savePool   func(object) object
	saveProbes func(object) object
}

func synthetic() *mock {
	m := &mock{now: time.Now().Unix()}
	rng := rand.New(rand.NewSource(5))
	regions := [][2]string{{"SG", "新加坡"}, {"HK", "香港"}, {"JP", "东京"}, {"TW", "台北"}, {"US", "洛杉矶"}, {"DE", "法兰克福"}}
	for i := range 64 {
		r := regions[i%6]
		name := fmt.Sprintf("%s %02d  ·  %s", r[1], i/6+1, []string{"专线", "高速", "标准", "直连"}[i%4])
		samples := make([]int, 12)
		for j := range samples {
			samples[j] = rng.Intn(44) + 51 + i*3
		}
		// Anchor the first standby row used by the confirmation click.
		if i == 2 {
			samples[11] = 49
		}
		if i%4 == 1 {
			samples[4] = 0
		}
		if i%13 == 9 {
			samples[11] = 0
		}
		var isolated int64
		if i == 17 {
			isolated = m.now + 300
		}
		m.nodes = append(m.nodes, object{"name": name, "region": r[0], "source": []string{"亚洲优选", "国际线路", "主订阅"}[i%3],
			"samples": samples, "at": m.now - 25 - int64(i), "standby": i >= 1 && i <= 5, "isolated": isolated})
	}
	events := make([]object, 10)
	for i := range events {
		events[i] = object{"at": m.now - 60 - int64(i)*681, "old": m.nodes[i+1]["name"], "new": m.nodes[i]["name"],
			"kind": []string{"自动恢复", "手动切换", "自动切换"}[i%3], "reason": []string{"primary", "用户选择了目标节点", "candidate passed repeated confirmation"}[i%3], "result": "成功"}
	}
	current := m.nodes[0]["name"]
	m.data = object{"v": 1, "ok": true, "message": "", "current": current, "mode": "linked", "online": true, "monitoring": true,
		"until": int64(0), "revision": "42", "groups": 3, "nodes": m.nodes, "events": events,
		"health": object{"node": current, "state": "normal", "at": m.now - 3, "reason": "当前出口检查通过"}}
	return m
}

func (m *mock) count() int {
	m.Lock()
	defer m.Unlock()
	return len(m.log)
}

func (m *mock) ops() string {
	m.Lock()
	defer m.Unlock()
	var names []string
	for _, req := range m.log {
		names = append(names, req.op)
	}
	return strings.Join(names, ",")
}

func (m *mock) elapsed(index int) time.Duration {
	m.Lock()
	defer m.Unlock()
	return m.log[index].at.Sub(m.log[1].at)
}

func (m *mock) protected() bool {
	m.Lock()
	defer m.Unlock()
	return m.data["until"].(int64) > 0
}

func (s *session) readOnly() {
	s.Helper()
	s.Lock()
	defer s.Unlock()
	s.check(len(s.log) > 0, "missing status request")
	for _, req := range s.log {
		s.check(req.op == "status", "unexpected mutation: %s", req.op)
	}
}

type behavior int

const (
	normal behavior = iota
	badReplies
	slowSwitch
	stalledSwitch
)

func (s *session) serve(mode behavior) {
	s.Helper()
	listener, err := net.Listen("unix", s.sock)
	s.must(err)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := listener.Accept()
			if err != nil {
				if s.Context().Err() == nil {
					s.Errorf("mock accept: %v", err)
				}
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				c.SetReadDeadline(time.Now().Add(4 * time.Second))
				var payload object
				if err := json.NewDecoder(c).Decode(&payload); err != nil {
					s.Errorf("request: %v", err)
					return
				}
				if err := s.reply(c, payload, mode); err != nil {
					s.Error(err)
				}
			}()
		}
	}()
	s.Cleanup(func() { listener.Close(); wg.Wait() })
}

func (s *session) delay(d time.Duration) bool {
	select {
	case <-s.Context().Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Each connection is independent so a status request during a slow mutation
// is recorded immediately. Validate the complete wire payload, not just the op.
func (s *session) reply(c net.Conn, p object, mode behavior) error {
	op, _ := p["op"].(string)
	s.Lock()
	rev := s.data["revision"]
	index := len(s.log)
	s.log = append(s.log, request{time.Now(), op})
	s.Unlock()
	delayed := mode == slowSwitch || mode == stalledSwitch
	valid := op == "status" && len(p) == 2
	if op == "switch" {
		valid = len(p) == 4 && p["revision"] == rev && p["target"] != nil && (!delayed || p["target"] == s.nodes[2]["name"])
	} else if op == "resume" {
		valid = len(p) == 3 && p["revision"] == rev
	} else if op == "set_pool" && s.savePool != nil {
		_, ok := p["pool"].(object)
		valid = ok && len(p) == 4 && p["revision"] == rev
	} else if op == "set_probes" && s.saveProbes != nil {
		_, ok := p["settings"].(object)
		valid = ok && len(p) == 4 && p["revision"] == rev
	}
	if p["v"] != float64(1) || !valid {
		return fmt.Errorf("unexpected desktop request: %v", p)
	}
	if mode == badReplies {
		switch index {
		case 0:
			_, err := c.Write([]byte("not JSON\n"))
			return err
		case 1:
			_, err := c.Write([]byte("{\"ok\":true,\"v\":2}\n"))
			return err
		case 2: // Fragment the valid response below.
		case 3:
			s.delay(6 * time.Second)
			return nil
		default:
			return fmt.Errorf("extra request during failure recovery")
		}
	}
	if op == "switch" && delayed {
		if mode == stalledSwitch {
			s.delay(59 * time.Second)
			return nil
		}
		if !s.delay(16500 * time.Millisecond) {
			return nil
		}
	}
	s.Lock()
	response := object{"v": 1, "ok": true, "message": ""}
	switch op {
	case "set_pool":
		response = s.savePool(p["pool"].(object))
	case "set_probes":
		response = s.saveProbes(p["settings"].(object))
	case "status":
		response = s.data
	case "switch":
		s.data["current"], s.data["until"], s.data["revision"] = p["target"], time.Now().Unix()+1800, "43"
		s.data["health"] = object{"node": p["target"], "state": "normal", "at": time.Now().Unix(), "reason": "切换后出口检查通过"}
		s.committed = true
	case "resume":
		s.data["until"], s.data["revision"] = int64(0), "44"
	}
	wire, err := json.Marshal(response)
	s.Unlock()
	if err != nil {
		return err
	}
	wire = append(wire, '\n')
	if mode == badReplies {
		for len(wire) > 199 {
			if _, err = c.Write(wire[:199]); err != nil {
				return err
			}
			wire = wire[199:]
		}
	}
	_, err = c.Write(wire)
	return err
}
