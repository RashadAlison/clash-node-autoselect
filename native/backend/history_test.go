package backend

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMemoryHistoryOrderAndIsolation(t *testing.T) {
	h := newMemoryHistory()
	if rows, err := h.events(); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty history: %v, %v", rows, err)
	}
	now := time.Now().Unix()
	first := Event{At: now, Old: "A", New: "B", Kind: "手动切换", Reason: "用户确认", Result: "成功"}
	second := first
	second.Result = "已回退"
	older := Event{At: now - 1, New: "A"}
	input := []Event{first, older, second, first}
	if err := h.append(input, nil); err != nil {
		t.Fatal(err)
	}
	input[0].Old = "modified"
	if err := h.append([]Event{first}, struct{}{}); err != nil {
		t.Fatal(err)
	}
	want := []Event{second, first, older}
	for range 2 {
		got, err := h.events()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("event order or deduplication: %v, %v", got, err)
		}
		got[0].New = "modified"
	}
	if got, err := newMemoryHistory().events(); err != nil || len(got) != 0 {
		t.Fatalf("two hosts shared event history: %v, %v", got, err)
	}
}

func TestMemoryHistorySevenDayCutoff(t *testing.T) {
	now := time.Unix(1_800_000_000, 900_000_000)
	h := &memoryHistory{now: func() time.Time { return now }}
	boundary := Event{At: now.Unix() - 604800}
	expired := Event{At: boundary.At - 1}
	if err := h.append([]Event{expired, boundary}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := h.events(); err != nil || !slices.Equal(got, []Event{boundary}) {
		t.Fatalf("inclusive cutoff: %v, %v", got, err)
	}
	now = now.Add(time.Second)
	if got, err := h.events(); err != nil || len(got) != 0 || len(h.rows) != 0 {
		t.Fatalf("read without a new append must expire stale rows: %v, %v", got, err)
	}
}

func TestMemoryHistoryLimitsAndAtomicAppend(t *testing.T) {
	h := newMemoryHistory().(*memoryHistory)
	now := time.Now().Unix()
	rows := make([]Event, 2200)
	for i := range rows {
		rows[i].At = now - int64((i*37)%len(rows))
	}
	if err := h.append(rows, nil); err != nil {
		t.Fatal(err)
	}
	if len(h.rows) != 2000 || h.rows[1999].At != now-1999 {
		t.Fatal("retention did not preserve the 2000 newest events")
	}
	oversized := Event{At: now, Reason: strings.Repeat("x", 512<<10)}
	if err := h.append([]Event{{At: now + 1}, oversized}, nil); !errors.Is(err, dbError) {
		t.Fatalf("oversized event: %v", err)
	}
	got, err := h.events()
	if err != nil || len(got) != 500 {
		t.Fatalf("read limit: %d, %v", len(got), err)
	}
	for i, row := range got {
		if row.At != now-int64(i) {
			t.Fatalf("unexpected row after rejected batch at index %d: %d", i, row.At)
		}
	}
}

func TestMemoryHistoryConcurrentReadersAndWriters(t *testing.T) {
	h := newMemoryHistory()
	now := time.Now().Unix()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 25 {
				event := Event{At: now - int64(j), New: strconv.Itoa(i)}
				if err := h.append([]Event{event, event}, nil); err != nil {
					t.Error(err)
					return
				}
				got, err := h.events()
				if err != nil || !slices.Contains(got, event) {
					t.Errorf("missing event %v: %v", event, err)
					return
				}
				got[0] = Event{}
			}
		})
	}
	wg.Wait()
	if got, err := h.events(); err != nil || len(got) != 200 {
		t.Fatalf("concurrent history: %d rows, %v", len(got), err)
	}
}
