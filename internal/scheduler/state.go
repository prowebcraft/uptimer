package scheduler

import (
	"time"

	"uptimer/internal/checker"
	"uptimer/internal/model"
	"uptimer/internal/notify"
)

// Evaluate applies a check result to the monitor state machine.
// It returns the heartbeat status, whether it is a status change, and an optional notification event.
//
// Rules (Uptime Kuma compatible, plus throttling):
//   - a failed check becomes PENDING while FailCount <= MaxRetries (and monitor was not DOWN), otherwise DOWN;
//   - DOWN notification is sent on transition; if suppressed by cooldown it is sent once the cooldown expires;
//   - while DOWN a reminder is sent every ResendEvery checks (respecting cooldown);
//   - UP notification is sent only if the DOWN notification was delivered (flapping protection).
func Evaluate(m *model.Monitor, st *model.MonitorState, res checker.Result, now time.Time) (model.Status, bool, *notify.Event) {
	prevStable := st.LastStable
	var status model.Status
	if res.OK {
		status = model.StatusUp
		st.FailCount = 0
	} else {
		st.FailCount++
		if prevStable != model.StatusDown && st.FailCount <= m.MaxRetries {
			status = model.StatusPending
		} else {
			status = model.StatusDown
		}
	}
	important := (status == model.StatusUp || status == model.StatusDown) && status != prevStable

	cooldown := time.Duration(m.NotifyCooldownSec) * time.Second
	coolingDown := cooldown > 0 && !st.LastNotifiedAt.IsZero() && now.Sub(st.LastNotifiedAt) < cooldown
	var ev *notify.Event
	mk := func(kind string) *notify.Event {
		return &notify.Event{Kind: kind, Monitor: m, Message: res.Message, LatencyMs: res.LatencyMs, At: now, DownSince: st.DownSince}
	}

	switch status {
	case model.StatusDown:
		if important {
			st.DownSince = now
			st.DownCount = 0
			st.DownNotified = false
		} else {
			st.DownCount++
		}
		switch {
		case coolingDown:
		case !st.DownNotified:
			ev = mk(notify.KindDown)
			st.DownNotified = true
			st.LastNotifiedAt = now
		case m.ResendEvery > 0 && st.DownCount > 0 && st.DownCount%m.ResendEvery == 0:
			ev = mk(notify.KindReminder)
			st.LastNotifiedAt = now
		}
	case model.StatusUp:
		if important && prevStable == model.StatusDown {
			if st.DownNotified && m.NotifyOnRecovery {
				ev = mk(notify.KindUp)
				st.LastNotifiedAt = now
			}
			st.DownNotified = false
			st.DownSince = time.Time{}
			st.DownCount = 0
		}
	}

	st.LastStatus = status
	if status == model.StatusUp || status == model.StatusDown {
		st.LastStable = status
	}
	return status, important, ev
}
