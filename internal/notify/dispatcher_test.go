package notify

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"uptimer/internal/model"
)

type fakeSender struct {
	mu    sync.Mutex
	times map[string][]time.Time
	fail  int // number of 429 responses before success
}

func (f *fakeSender) Send(_ context.Context, n *model.Notification, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		return &RetryAfterError{After: 10 * time.Millisecond}
	}
	f.times[n.ChatID] = append(f.times[n.ChatID], time.Now())
	return nil
}

func TestDispatcherPerChatLimitAndRetry(t *testing.T) {
	fs := &fakeSender{times: map[string][]time.Time{}, fail: 1}
	d := NewDispatcher(fs)
	d.perChatGap = 100 * time.Millisecond
	d.globalGap = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	go d.Run(ctx)

	a := &model.Notification{Name: "a", ChatID: "1"}
	b := &model.Notification{Name: "b", ChatID: "2"}
	d.Enqueue([]*model.Notification{a, b}, "m1")
	d.Enqueue([]*model.Notification{a}, "m2")
	time.Sleep(500 * time.Millisecond)
	cancel()
	d.Wait()

	if len(fs.times["1"]) != 2 || len(fs.times["2"]) != 1 {
		t.Fatalf("unexpected deliveries: %v", fs.times)
	}
	if gap := fs.times["1"][1].Sub(fs.times["1"][0]); gap < 90*time.Millisecond {
		t.Fatalf("per-chat gap too small: %s", gap)
	}
}

func TestFormat(t *testing.T) {
	m := &model.Monitor{Name: "API <prod>", Type: model.TypeVLESS, VLESSLink: "vless://secret-uuid@vpn.example.com:443?security=reality#NL"}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := Format(Event{Kind: KindUp, Monitor: m, At: now, DownSince: now.Add(-90 * time.Minute), LatencyMs: 120}, time.UTC)
	for _, want := range []string{"API &lt;prod&gt;", "was down 1h 30m", "vpn.example.com:443 #NL", "120 ms"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %q", want, s)
		}
	}
	if strings.Contains(s, "secret-uuid") {
		t.Error("uuid leaked into message")
	}
}
