package backend

import (
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"sync"
	"time"
)

type Event struct {
	At     int64  `json:"at"`
	Old    string `json:"old"`
	New    string `json:"new"`
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
	Result string `json:"result"`
}

var dbError = errors.New("历史库访问失败")

type history interface {
	append([]Event, any) error
	events() ([]Event, error)
}

const (
	historyLifetime = 7 * 24 * time.Hour
	historyCapacity = 2000
	historyPageSize = 500
)

// memoryHistory keeps only desktop events for the lifetime of one host.
// Unlike SQLite it does not persist events or collect per-round statistics.
type memoryHistory struct {
	mu   sync.Mutex
	now  func() time.Time
	rows []Event // Newest first, with later inserts first for equal timestamps.
}

func newMemoryHistory() history {
	return &memoryHistory{now: time.Now}
}

func (h *memoryHistory) prune() int64 {
	cutoff := h.now().Add(-historyLifetime).Unix()
	end := sort.Search(len(h.rows), func(i int) bool { return h.rows[i].At < cutoff })
	h.rows = slices.Delete(h.rows, end, len(h.rows))
	return cutoff
}

func (h *memoryHistory) append(events []Event, _ any) error {
	// Validate the entire batch before changing the history, as in a transaction.
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil || len(data) > 512<<10 {
			return dbError
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	cutoff := h.prune()
	for _, event := range events {
		if event.At < cutoff {
			continue
		}
		i := sort.Search(len(h.rows), func(i int) bool { return h.rows[i].At <= event.At })
		if i == historyCapacity {
			continue
		}
		// Duplicate imports must not move a row ahead of its same-second peers.
		end := i
		for end < len(h.rows) && h.rows[end].At == event.At {
			end++
		}
		if slices.Contains(h.rows[i:end], event) {
			continue
		}
		if len(h.rows) == historyCapacity {
			h.rows = h.rows[:historyCapacity-1]
		}
		h.rows = slices.Insert(h.rows, i, event)
	}
	return nil
}

func (h *memoryHistory) events() ([]Event, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prune()
	out := make([]Event, min(len(h.rows), historyPageSize))
	copy(out, h.rows)
	return out, nil
}
