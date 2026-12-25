// Package scheduler runs monitor checks in background goroutines.
package scheduler

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"uptimer/internal/checker"
	"uptimer/internal/model"
	"uptimer/internal/notify"
	"uptimer/internal/store"
)

// RecentSize is the number of heartbeats kept in memory per monitor (for the dashboard bars).
const RecentSize = 50

// Snapshot is a read-only view of a monitor's runtime state.
type Snapshot struct {
	Status    model.Status
	Recent    []model.Heartbeat
	LastCheck time.Time
	Message   string
	LatencyMs int
	DownSince time.Time
}

type runner struct {
	m       *model.Monitor
	state   model.MonitorState
	recent  []model.Heartbeat
	cancel  context.CancelFunc
	trigger chan struct{}
	done    chan struct{}
}

type Scheduler struct {
	store      *store.Store
	checker    *checker.Checker
	vless      *checker.VLESSPool
	dispatcher *notify.Dispatcher
	loc        *time.Location
	retention  time.Duration
	sem        chan struct{}

	ctx     context.Context
	mu      sync.RWMutex
	runners map[int64]*runner

	writes chan write
	wg     sync.WaitGroup
}

type write struct {
	beat  model.Heartbeat
	state model.MonitorState
}

func New(st *store.Store, ch *checker.Checker, vless *checker.VLESSPool, d *notify.Dispatcher,
	maxConcurrent int, retention time.Duration, loc *time.Location) *Scheduler {
	return &Scheduler{
		store: st, checker: ch, vless: vless, dispatcher: d, loc: loc, retention: retention,
		sem:     make(chan struct{}, maxConcurrent),
		runners: map[int64]*runner{},
		writes:  make(chan write, 1000),
	}
}

// Start loads monitors and starts background goroutines.
func (s *Scheduler) Start(ctx context.Context) error {
	s.ctx = ctx
	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		return err
	}
	states, err := s.store.LoadStates(ctx)
	if err != nil {
		return err
	}
	s.wg.Add(2)
	go s.writer()
	go s.janitor()
	for _, m := range monitors {
		r := &runner{m: m, state: model.MonitorState{MonitorID: m.ID, LastStatus: model.StatusUnknown, LastStable: model.StatusUnknown}}
		if st, ok := states[m.ID]; ok {
			r.state = *st
		}
		if beats, err := s.store.RecentHeartbeats(ctx, m.ID, RecentSize); err == nil {
			r.recent = beats
		}
		s.mu.Lock()
		s.runners[m.ID] = r
		s.mu.Unlock()
		if m.Active {
			s.launch(r, true)
		}
	}
	slog.Info("scheduler started", "monitors", len(monitors))
	return nil
}

// Wait blocks until all goroutines exit (after ctx cancellation).
func (s *Scheduler) Wait() {
	s.mu.RLock()
	var dones []chan struct{}
	for _, r := range s.runners {
		if r.done != nil {
			dones = append(dones, r.done)
		}
	}
	s.mu.RUnlock()
	for _, d := range dones {
		<-d
	}
	close(s.writes)
	s.wg.Wait()
}

func (s *Scheduler) launch(r *runner, jitter bool) {
	ctx, cancel := context.WithCancel(s.ctx)
	r.cancel = cancel
	r.trigger = make(chan struct{}, 1)
	r.done = make(chan struct{})
	go s.loop(ctx, r, jitter)
}

func (s *Scheduler) stop(r *runner) {
	if r.cancel != nil {
		r.cancel()
		<-r.done
		r.cancel = nil
	}
	s.vless.Remove(r.m.ID)
}

// Upsert (re)starts a monitor after it was created or edited.
func (s *Scheduler) Upsert(m *model.Monitor) {
	s.mu.Lock()
	r, ok := s.runners[m.ID]
	if !ok {
		r = &runner{m: m, state: model.MonitorState{MonitorID: m.ID, LastStatus: model.StatusUnknown, LastStable: model.StatusUnknown}}
		s.runners[m.ID] = r
	}
	s.mu.Unlock()
	if ok {
		s.stop(r)
	}
	s.mu.Lock()
	r.m = m
	s.mu.Unlock()
	if m.Active {
		s.launch(r, false)
	}
}

// Remove stops and forgets a monitor.
func (s *Scheduler) Remove(id int64) {
	s.mu.Lock()
	r, ok := s.runners[id]
	delete(s.runners, id)
	s.mu.Unlock()
	if ok {
		s.stop(r)
	}
}

// CheckNow triggers an immediate check.
func (s *Scheduler) CheckNow(id int64) {
	s.mu.RLock()
	r := s.runners[id]
	s.mu.RUnlock()
	if r != nil && r.trigger != nil && r.cancel != nil {
		select {
		case r.trigger <- struct{}{}:
		default:
		}
	}
}

// Snapshot returns runtime info about a monitor.
func (s *Scheduler) Snapshot(id int64) Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r := s.runners[id]
	if r == nil {
		return Snapshot{Status: model.StatusUnknown}
	}
	snap := Snapshot{Status: r.state.LastStatus, Recent: slices.Clone(r.recent), DownSince: r.state.DownSince}
	if !r.m.Active {
		snap.Status = model.StatusPaused
	}
	if n := len(r.recent); n > 0 {
		last := r.recent[n-1]
		snap.LastCheck, snap.Message, snap.LatencyMs = last.CreatedAt, last.Message, last.LatencyMs
	}
	return snap
}

func (s *Scheduler) loop(ctx context.Context, r *runner, jitter bool) {
	defer close(r.done)
	m := r.m
	interval := time.Duration(m.IntervalSec) * time.Second
	retry := time.Duration(m.RetryIntervalSec) * time.Second
	if retry <= 0 {
		retry = interval
	}
	delay := time.Duration(0)
	if jitter {
		// spread checks after restart to avoid a thundering herd
		delay = time.Duration(rand.Int64N(int64(min(interval, 15*time.Second)) + 1))
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-r.trigger:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}

		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		res := s.checker.Check(ctx, m)
		<-s.sem
		if ctx.Err() != nil {
			return // monitor stopped/edited during the check: drop the result
		}

		status := s.apply(r, res)
		next := interval
		if status == model.StatusPending {
			next = retry
		}
		timer.Reset(next)
	}
}

func (s *Scheduler) apply(r *runner, res checker.Result) model.Status {
	now := time.Now().UTC()
	s.mu.Lock()
	status, important, ev := Evaluate(r.m, &r.state, res, now)
	beat := model.Heartbeat{
		MonitorID: r.m.ID, Status: status, LatencyMs: res.LatencyMs, HTTPCode: res.HTTPCode,
		Message: res.Message, Important: important, CreatedAt: now,
	}
	r.recent = append(r.recent, beat)
	if len(r.recent) > RecentSize {
		r.recent = slices.Delete(r.recent, 0, len(r.recent)-RecentSize)
	}
	state := r.state
	notificationIDs := slices.Clone(r.m.NotificationIDs)
	s.mu.Unlock()

	slog.Debug("check", "monitor", r.m.Name, "status", status, "latency", res.LatencyMs, "msg", res.Message)
	if important {
		slog.Info("status changed", "monitor", r.m.Name, "status", status, "msg", res.Message)
	}
	select {
	case s.writes <- write{beat: beat, state: state}:
	default:
		slog.Warn("heartbeat write queue is full, dropping", "monitor", r.m.ID)
	}
	if ev != nil && len(notificationIDs) > 0 {
		go s.notify(*ev, notificationIDs)
	}
	return status
}

func (s *Scheduler) notify(ev notify.Event, ids []int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	all, err := s.store.ListNotifications(ctx)
	if err != nil {
		slog.Error("load notifications", "err", err)
		return
	}
	var targets []*model.Notification
	for _, n := range all {
		if slices.Contains(ids, n.ID) {
			targets = append(targets, n)
		}
	}
	slog.Info("notify", "monitor", ev.Monitor.Name, "kind", ev.Kind, "channels", len(targets))
	s.dispatcher.Enqueue(targets, notify.Format(ev, s.loc))
}

func (s *Scheduler) exists(id int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.runners[id]
	return ok
}

// writer batches heartbeats and state updates into the database.
func (s *Scheduler) writer() {
	defer s.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var beats []model.Heartbeat
	states := map[int64]model.MonitorState{}
	flush := func() {
		if len(beats) == 0 && len(states) == 0 {
			return
		}
		var stList []model.MonitorState
		for id, st := range states {
			if s.exists(id) {
				stList = append(stList, st)
			}
		}
		beats = slices.DeleteFunc(beats, func(b model.Heartbeat) bool { return !s.exists(b.MonitorID) })
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := s.store.SaveBatch(ctx, beats, stList)
		cancel()
		if err != nil {
			slog.Error("save heartbeats", "err", err, "count", len(beats))
			if len(beats) < 5000 {
				return // keep buffer, retry on next tick
			}
		}
		beats = beats[:0]
		clear(states)
	}
	for {
		select {
		case w, ok := <-s.writes:
			if !ok {
				flush()
				return
			}
			beats = append(beats, w.beat)
			states[w.state.MonitorID] = w.state
			if len(beats) >= 200 {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

// janitor removes old heartbeats once an hour.
func (s *Scheduler) janitor() {
	defer s.wg.Done()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	run := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := s.store.Cleanup(ctx, s.retention); err != nil {
			slog.Error("cleanup", "err", err)
		}
	}
	run()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// UpdateNotifications replaces notification links of a running monitor without restarting it.
func (s *Scheduler) UpdateNotifications(id int64, ids []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runners[id]; r != nil {
		m := *r.m
		m.NotificationIDs = slices.Clone(ids)
		r.m = &m
	}
}
