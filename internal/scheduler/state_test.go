package scheduler

import (
	"testing"
	"time"

	"uptimer/internal/checker"
	"uptimer/internal/model"
	"uptimer/internal/notify"
)

type step struct {
	ok     bool
	after  time.Duration // time since previous step
	status model.Status
	notify string // "" = none
}

func run(t *testing.T, m *model.Monitor, steps []step) {
	t.Helper()
	st := &model.MonitorState{LastStatus: model.StatusUnknown, LastStable: model.StatusUnknown}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, s := range steps {
		now = now.Add(s.after)
		status, _, ev := Evaluate(m, st, checker.Result{OK: s.ok, Message: "x"}, now)
		got := ""
		if ev != nil {
			got = ev.Kind
		}
		if status != s.status || got != s.notify {
			t.Fatalf("step %d: got status=%s notify=%q, want status=%s notify=%q", i, status, got, s.status, s.notify)
		}
	}
}

const min1 = time.Minute

func TestEvaluateRetries(t *testing.T) {
	m := &model.Monitor{MaxRetries: 2, NotifyOnRecovery: true}
	run(t, m, []step{
		{true, min1, model.StatusUp, ""},
		{false, min1, model.StatusPending, ""},
		{false, min1, model.StatusPending, ""},
		{false, min1, model.StatusDown, notify.KindDown},
		{false, min1, model.StatusDown, ""},
		{true, min1, model.StatusUp, notify.KindUp},
		{false, min1, model.StatusPending, ""},
		{true, min1, model.StatusUp, ""},
	})
}

func TestEvaluateFirstBeatDown(t *testing.T) {
	m := &model.Monitor{NotifyOnRecovery: true}
	run(t, m, []step{
		{false, 0, model.StatusDown, notify.KindDown},
		{true, min1, model.StatusUp, notify.KindUp},
	})
}

func TestEvaluateResend(t *testing.T) {
	m := &model.Monitor{ResendEvery: 3}
	run(t, m, []step{
		{false, min1, model.StatusDown, notify.KindDown},
		{false, min1, model.StatusDown, ""},
		{false, min1, model.StatusDown, ""},
		{false, min1, model.StatusDown, notify.KindReminder},
		{false, min1, model.StatusDown, ""},
		{false, min1, model.StatusDown, ""},
		{false, min1, model.StatusDown, notify.KindReminder},
		{true, min1, model.StatusUp, ""}, // NotifyOnRecovery=false
	})
}

func TestEvaluateCooldownFlapping(t *testing.T) {
	m := &model.Monitor{NotifyCooldownSec: 600, NotifyOnRecovery: true}
	run(t, m, []step{
		{false, min1, model.StatusDown, notify.KindDown},
		{true, min1, model.StatusUp, notify.KindUp},           // recovery always reported after a delivered DOWN
		{false, min1, model.StatusDown, ""},                   // suppressed by cooldown
		{true, min1, model.StatusUp, ""},                      // DOWN was not delivered -> no UP either
		{false, min1, model.StatusDown, ""},                   // still in cooldown
		{false, 10 * min1, model.StatusDown, notify.KindDown}, // cooldown expired, still DOWN -> deliver
		{true, min1, model.StatusUp, notify.KindUp},
	})
}
