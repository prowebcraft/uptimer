package web

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"uptimer/internal/checker"
	"uptimer/internal/model"
	"uptimer/internal/scheduler"
	"uptimer/internal/store"
)

type monitorRow struct {
	M     *model.Monitor
	Snap  scheduler.Snapshot
	Up24  model.Stats
	Up30  model.Stats
	Bars  []model.Heartbeat // padded to RecentSize (nil entries are empty slots)
	Empty int
}

type indexData struct {
	Rows    []monitorRow
	Up      int
	Down    int
	Pending int
	Paused  int
}

func (s *Server) buildRows(r *http.Request) (*indexData, error) {
	ctx := r.Context()
	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	st24, err := s.store.StatsSince(ctx, now.Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	st30, err := s.store.StatsSince(ctx, now.Add(-30*24*time.Hour))
	if err != nil {
		return nil, err
	}
	d := &indexData{}
	for _, m := range monitors {
		snap := s.sched.Snapshot(m.ID)
		row := monitorRow{M: m, Snap: snap, Up24: st24[m.ID], Up30: st30[m.ID], Bars: snap.Recent}
		row.Empty = scheduler.RecentSize - len(snap.Recent)
		switch snap.Status {
		case model.StatusUp:
			d.Up++
		case model.StatusDown:
			d.Down++
		case model.StatusPending:
			d.Pending++
		case model.StatusPaused:
			d.Paused++
		}
		d.Rows = append(d.Rows, row)
	}
	// DOWN first, then pending, then the rest (stable sort keeps names order).
	slices.SortStableFunc(d.Rows, func(a, b monitorRow) int { return rank(a.Snap.Status) - rank(b.Snap.Status) })
	return d, nil
}

func rank(s model.Status) int {
	switch s {
	case model.StatusDown:
		return 0
	case model.StatusPending:
		return 1
	case model.StatusPaused:
		return 3
	default:
		return 2
	}
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	d, err := s.buildRows(r)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.render(w, r, "index", "monitors", "Monitors", d)
}

func (s *Server) monitorRows(w http.ResponseWriter, r *http.Request) {
	d, err := s.buildRows(r)
	if err != nil {
		s.serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.pages["index"].ExecuteTemplate(w, "rows", pageData{Data: d}); err != nil {
		s.serverError(w, err)
	}
}

type monitorFormData struct {
	M               *model.Monitor
	Notifications   []*model.Notification
	Errors          map[string]string
	HeadersText     string
	ExpectText      string
	Methods         []string
	DefaultVLESSURL string
}

func (s *Server) renderMonitorForm(w http.ResponseWriter, r *http.Request, code int, m *model.Monitor, headersText, expectText string, errs map[string]string) {
	list, err := s.store.ListNotifications(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}
	title := "New monitor"
	if m.ID != 0 {
		title = "Edit " + m.Name
	}
	s.renderStatus(w, r, code, "monitor_form", "monitors", title, monitorFormData{
		M: m, Notifications: list, Errors: errs, HeadersText: headersText, ExpectText: expectText,
		Methods:         []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		DefaultVLESSURL: checker.DefaultVLESSTarget,
	})
}

func defaultMonitor() *model.Monitor {
	return &model.Monitor{
		Type: model.TypeHTTP, Method: "GET", IntervalSec: 60, TimeoutSec: 30, RetryIntervalSec: 60, MaxRetries: 1,
		AcceptedCodes: "200-299", MaxRedirects: 10, Active: true, NotifyOnRecovery: true,
	}
}

func (s *Server) newMonitor(w http.ResponseWriter, r *http.Request) {
	m := defaultMonitor()
	if list, err := s.store.ListNotifications(r.Context()); err == nil {
		for _, n := range list {
			if n.IsDefault {
				m.NotificationIDs = append(m.NotificationIDs, n.ID)
			}
		}
	}
	s.renderMonitorForm(w, r, http.StatusOK, m, "", "", nil)
}

func (s *Server) loadMonitor(w http.ResponseWriter, r *http.Request) (*model.Monitor, bool) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return nil, false
	}
	m, err := s.store.GetMonitor(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		s.serverError(w, err)
		return nil, false
	}
	return m, true
}

func (s *Server) editMonitor(w http.ResponseWriter, r *http.Request) {
	m, ok := s.loadMonitor(w, r)
	if !ok {
		return
	}
	s.renderMonitorForm(w, r, http.StatusOK, m, checker.FormatHeaderLines(m.Headers), checker.FormatExpectHeaders(m.ExpectHeaders), nil)
}

func (s *Server) cloneMonitor(w http.ResponseWriter, r *http.Request) {
	m, ok := s.loadMonitor(w, r)
	if !ok {
		return
	}
	m.ID = 0
	m.Name += " (copy)"
	s.renderMonitorForm(w, r, http.StatusOK, m, checker.FormatHeaderLines(m.Headers), checker.FormatExpectHeaders(m.ExpectHeaders), nil)
}

func formInt(r *http.Request, key string, lo, hi int, errs map[string]string) int {
	v, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue(key)))
	if err != nil || v < lo || v > hi {
		errs[key] = "must be between " + strconv.Itoa(lo) + " and " + strconv.Itoa(hi)
	}
	return v
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (s *Server) saveMonitor(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	errs := map[string]string{}
	m := &model.Monitor{
		Name:             strings.TrimSpace(r.PostFormValue("name")),
		Type:             r.PostFormValue("type"),
		URL:              strings.TrimSpace(r.PostFormValue("url")),
		Method:           strings.ToUpper(r.PostFormValue("method")),
		Body:             r.PostFormValue("body"),
		IntervalSec:      formInt(r, "interval_sec", 10, 86400, errs),
		TimeoutSec:       formInt(r, "timeout_sec", 1, 300, errs),
		RetryIntervalSec: formInt(r, "retry_interval_sec", 10, 86400, errs),
		MaxRetries:       formInt(r, "max_retries", 0, 50, errs),
		AcceptedCodes:    strings.TrimSpace(r.PostFormValue("accepted_codes")),
		Keyword:          r.PostFormValue("keyword"),
		KeywordInvert:    r.PostFormValue("keyword_invert") == "on",
		KeywordRegex:     r.PostFormValue("keyword_regex") == "on",
		IgnoreTLS:        r.PostFormValue("ignore_tls") == "on",
		MaxRedirects:     formInt(r, "max_redirects", 0, 30, errs),
		VLESSLink:        strings.TrimSpace(r.PostFormValue("vless_link")),
		Active:           r.PostFormValue("active") == "on",

		NotifyCooldownSec: formInt(r, "notify_cooldown_sec", 0, 7*86400, errs),
		ResendEvery:       formInt(r, "resend_every", 0, 10000, errs),
		NotifyOnRecovery:  r.PostFormValue("notify_on_recovery") == "on",
	}
	if id, ok := pathID(r); ok {
		m.ID = id
	}
	for _, v := range r.PostForm["notifications"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			m.NotificationIDs = append(m.NotificationIDs, id)
		}
	}
	if m.Name == "" || len(m.Name) > 255 {
		errs["name"] = "required, up to 255 characters"
	}
	switch m.Type {
	case model.TypeHTTP:
		if !validHTTPURL(m.URL) {
			errs["url"] = "valid http(s) URL is required"
		}
	case model.TypeVLESS:
		if m.URL != "" && !validHTTPURL(m.URL) {
			errs["url"] = "must be a http(s) URL or empty"
		}
		if err := checker.ValidateVLESS(m.VLESSLink); err != nil {
			errs["vless_link"] = err.Error()
		}
	default:
		errs["type"] = "unknown type"
	}
	if m.Type != model.TypeVLESS {
		m.VLESSLink = ""
	}
	if !slices.Contains([]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}, m.Method) {
		errs["method"] = "unsupported method"
	}
	if m.TimeoutSec > m.IntervalSec && errs["timeout_sec"] == "" {
		errs["timeout_sec"] = "must not exceed check interval"
	}
	if _, err := checker.ParseCodes(m.AcceptedCodes); err != nil {
		errs["accepted_codes"] = err.Error()
	}
	if m.KeywordRegex && m.Keyword != "" {
		if _, err := regexp.Compile(m.Keyword); err != nil {
			errs["keyword"] = "invalid regex: " + err.Error()
		}
	}
	headersText := r.PostFormValue("headers")
	expectText := r.PostFormValue("expect_headers")
	var err error
	if m.Headers, err = checker.ParseHeaderLines(headersText); err != nil {
		errs["headers"] = err.Error()
	}
	if m.ExpectHeaders, err = checker.ParseExpectHeaders(expectText); err != nil {
		errs["expect_headers"] = err.Error()
	}
	if len(errs) > 0 {
		s.renderMonitorForm(w, r, http.StatusUnprocessableEntity, m, headersText, expectText, errs)
		return
	}
	if err := s.store.SaveMonitor(r.Context(), m); err != nil {
		s.serverError(w, err)
		return
	}
	saved, err := s.store.GetMonitor(r.Context(), m.ID)
	if err != nil {
		s.serverError(w, err)
		return
	}
	s.sched.Upsert(saved)
	redirectFlash(w, r, "/monitors/"+strconv.FormatInt(m.ID, 10), "Saved")
}

func (s *Server) deleteMonitor(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.sched.Remove(id)
	if err := s.store.DeleteMonitor(r.Context(), id); err != nil {
		s.serverError(w, err)
		return
	}
	redirectFlash(w, r, "/", "Monitor deleted")
}

func (s *Server) toggleMonitor(w http.ResponseWriter, r *http.Request) {
	m, ok := s.loadMonitor(w, r)
	if !ok {
		return
	}
	m.Active = !m.Active
	if err := s.store.SetMonitorActive(r.Context(), m.ID, m.Active); err != nil {
		s.serverError(w, err)
		return
	}
	s.sched.Upsert(m)
	flash := "Paused"
	if m.Active {
		flash = "Resumed"
	}
	redirectFlash(w, r, "/monitors/"+strconv.FormatInt(m.ID, 10), flash)
}

func (s *Server) checkMonitor(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.sched.CheckNow(id)
	if r.Header.Get("X-Requested-With") == "fetch" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	redirectFlash(w, r, "/monitors/"+strconv.FormatInt(id, 10), "Check started")
}

type detailData struct {
	M      *model.Monitor
	Snap   scheduler.Snapshot
	Stats  map[string]model.Stats
	Chart  chartData
	Events []model.Heartbeat
	Beats  []model.Heartbeat // latest first, for the table
	Target string
}

func (s *Server) monitorDetail(w http.ResponseWriter, r *http.Request) {
	m, ok := s.loadMonitor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	now := time.Now()
	d := detailData{M: m, Snap: s.sched.Snapshot(m.ID), Stats: map[string]model.Stats{}}
	for label, dur := range map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour} {
		all, err := s.store.StatsSince(ctx, now.Add(-dur))
		if err != nil {
			s.serverError(w, err)
			return
		}
		d.Stats[label] = all[m.ID]
	}
	beats, err := s.store.HeartbeatsSince(ctx, m.ID, now.Add(-24*time.Hour), 3000)
	if err != nil {
		s.serverError(w, err)
		return
	}
	d.Chart = buildChart(beats, s.loc)
	if d.Events, err = s.store.Events(ctx, m.ID, 30); err != nil {
		s.serverError(w, err)
		return
	}
	for i := len(beats) - 1; i >= 0 && len(d.Beats) < 25; i-- {
		d.Beats = append(d.Beats, beats[i])
	}
	d.Target = m.URL
	if m.Type == model.TypeVLESS && d.Target == "" {
		d.Target = checker.DefaultVLESSTarget
	}
	s.render(w, r, "monitor_detail", "monitors", m.Name, d)
}
