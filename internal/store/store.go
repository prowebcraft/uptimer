// Package store implements MySQL persistence.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"uptimer/internal/model"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

// Open connects to MySQL, waiting for it to become available, and runs migrations.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DB_DSN: %w", err)
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["time_zone"] = "'+00:00'"
	cfg.Params["charset"] = "utf8mb4"

	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)

	deadline := time.Now().Add(90 * time.Second)
	for {
		err = db.PingContext(ctx)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("connect to mysql: %w", err)
		}
		slog.Info("waiting for mysql", "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name VARCHAR(255) PRIMARY KEY, applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		return err
	}
	files, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE name=?`, f).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		data, _ := migrationsFS.ReadFile(f)
		for _, stmt := range strings.Split(string(data), ";") {
			if strings.TrimSpace(stmt) == "" {
				continue
			}
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO schema_migrations(name) VALUES (?)`, f); err != nil {
			return err
		}
		slog.Info("migration applied", "name", f)
	}
	return nil
}

// ---------- monitors ----------

const monitorCols = `id, name, type, url, method, COALESCE(headers,''), COALESCE(body,''), interval_sec, timeout_sec,
	retry_interval_sec, max_retries, accepted_codes, keyword, keyword_invert, keyword_regex, COALESCE(expect_headers,''),
	ignore_tls, max_redirects, COALESCE(vless_link,''), active, notify_cooldown_sec, resend_every, notify_on_recovery,
	created_at, updated_at`

type scanner interface{ Scan(...any) error }

func scanMonitor(r scanner) (*model.Monitor, error) {
	m := &model.Monitor{}
	var headers, expect string
	err := r.Scan(&m.ID, &m.Name, &m.Type, &m.URL, &m.Method, &headers, &m.Body, &m.IntervalSec, &m.TimeoutSec,
		&m.RetryIntervalSec, &m.MaxRetries, &m.AcceptedCodes, &m.Keyword, &m.KeywordInvert, &m.KeywordRegex, &expect,
		&m.IgnoreTLS, &m.MaxRedirects, &m.VLESSLink, &m.Active, &m.NotifyCooldownSec, &m.ResendEvery, &m.NotifyOnRecovery,
		&m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if headers != "" {
		_ = json.Unmarshal([]byte(headers), &m.Headers)
	}
	if expect != "" {
		_ = json.Unmarshal([]byte(expect), &m.ExpectHeaders)
	}
	return m, nil
}

func (s *Store) ListMonitors(ctx context.Context) ([]*model.Monitor, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+monitorCols+` FROM monitors ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Monitor
	byID := map[int64]*model.Monitor{}
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
		byID[m.ID] = m
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	links, err := s.db.QueryContext(ctx, `SELECT monitor_id, notification_id FROM monitor_notifications`)
	if err != nil {
		return nil, err
	}
	defer links.Close()
	for links.Next() {
		var mid, nid int64
		if err := links.Scan(&mid, &nid); err != nil {
			return nil, err
		}
		if m := byID[mid]; m != nil {
			m.NotificationIDs = append(m.NotificationIDs, nid)
		}
	}
	return out, links.Err()
}

func (s *Store) GetMonitor(ctx context.Context, id int64) (*model.Monitor, error) {
	m, err := scanMonitor(s.db.QueryRowContext(ctx, `SELECT `+monitorCols+` FROM monitors WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT notification_id FROM monitor_notifications WHERE monitor_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var nid int64
		if err := rows.Scan(&nid); err != nil {
			return nil, err
		}
		m.NotificationIDs = append(m.NotificationIDs, nid)
	}
	return m, rows.Err()
}

func jsonOrNull(v any, empty bool) any {
	if empty {
		return nil
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// SaveMonitor inserts (ID == 0) or updates a monitor together with its notification links.
func (s *Store) SaveMonitor(ctx context.Context, m *model.Monitor) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := []any{m.Name, m.Type, m.URL, m.Method, jsonOrNull(m.Headers, len(m.Headers) == 0), m.Body, m.IntervalSec,
		m.TimeoutSec, m.RetryIntervalSec, m.MaxRetries, m.AcceptedCodes, m.Keyword, m.KeywordInvert, m.KeywordRegex,
		jsonOrNull(m.ExpectHeaders, len(m.ExpectHeaders) == 0), m.IgnoreTLS, m.MaxRedirects, m.VLESSLink, m.Active,
		m.NotifyCooldownSec, m.ResendEvery, m.NotifyOnRecovery}
	const cols = `name=?, type=?, url=?, method=?, headers=?, body=?, interval_sec=?, timeout_sec=?, retry_interval_sec=?,
		max_retries=?, accepted_codes=?, keyword=?, keyword_invert=?, keyword_regex=?, expect_headers=?, ignore_tls=?,
		max_redirects=?, vless_link=?, active=?, notify_cooldown_sec=?, resend_every=?, notify_on_recovery=?`
	if m.ID == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO monitors SET `+cols, args...)
		if err != nil {
			return err
		}
		m.ID, _ = res.LastInsertId()
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE monitors SET `+cols+` WHERE id=?`, append(args, m.ID)...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitor_notifications WHERE monitor_id=?`, m.ID); err != nil {
			return err
		}
	}
	for _, nid := range m.NotificationIDs {
		if _, err := tx.ExecContext(ctx, `INSERT IGNORE INTO monitor_notifications(monitor_id, notification_id) VALUES (?,?)`, m.ID, nid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) SetMonitorActive(ctx context.Context, id int64, active bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE monitors SET active=? WHERE id=?`, active, id)
	return err
}

func (s *Store) DeleteMonitor(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM monitors WHERE id=?`,
		`DELETE FROM monitor_notifications WHERE monitor_id=?`,
		`DELETE FROM monitor_state WHERE monitor_id=?`,
		`DELETE FROM stats_hourly WHERE monitor_id=?`,
		`DELETE FROM heartbeats WHERE monitor_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------- notifications ----------

func (s *Store) ListNotifications(ctx context.Context) ([]*model.Notification, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, bot_token, chat_id, thread_id, silent, is_default FROM notifications ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.Notification
	for rows.Next() {
		n := &model.Notification{}
		if err := rows.Scan(&n.ID, &n.Name, &n.BotToken, &n.ChatID, &n.ThreadID, &n.Silent, &n.IsDefault); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) GetNotification(ctx context.Context, id int64) (*model.Notification, error) {
	n := &model.Notification{}
	err := s.db.QueryRowContext(ctx, `SELECT id, name, bot_token, chat_id, thread_id, silent, is_default FROM notifications WHERE id=?`, id).
		Scan(&n.ID, &n.Name, &n.BotToken, &n.ChatID, &n.ThreadID, &n.Silent, &n.IsDefault)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return n, err
}

func (s *Store) SaveNotification(ctx context.Context, n *model.Notification) error {
	args := []any{n.Name, n.BotToken, n.ChatID, n.ThreadID, n.Silent, n.IsDefault}
	const cols = `name=?, bot_token=?, chat_id=?, thread_id=?, silent=?, is_default=?`
	if n.ID == 0 {
		res, err := s.db.ExecContext(ctx, `INSERT INTO notifications SET `+cols, args...)
		if err != nil {
			return err
		}
		n.ID, _ = res.LastInsertId()
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notifications SET `+cols+` WHERE id=?`, append(args, n.ID)...)
	return err
}

func (s *Store) DeleteNotification(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM monitor_notifications WHERE notification_id=?`, id); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM notifications WHERE id=?`, id)
	return err
}

// ---------- state & heartbeats ----------

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func (s *Store) LoadStates(ctx context.Context) (map[int64]*model.MonitorState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT monitor_id, last_status, last_stable, fail_count, down_count, down_notified,
		last_notified_at, down_since FROM monitor_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*model.MonitorState{}
	for rows.Next() {
		st := &model.MonitorState{}
		var ln, ds sql.NullTime
		if err := rows.Scan(&st.MonitorID, &st.LastStatus, &st.LastStable, &st.FailCount, &st.DownCount, &st.DownNotified, &ln, &ds); err != nil {
			return nil, err
		}
		st.LastNotifiedAt, st.DownSince = ln.Time, ds.Time
		out[st.MonitorID] = st
	}
	return out, rows.Err()
}

// RecentHeartbeats returns last `limit` heartbeats for every monitor, oldest first.
func (s *Store) RecentHeartbeats(ctx context.Context, monitorID int64, limit int) ([]model.Heartbeat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, monitor_id, status, latency_ms, http_code, message, important, created_at
		FROM heartbeats WHERE monitor_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, monitorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Heartbeat
	for rows.Next() {
		var h model.Heartbeat
		if err := rows.Scan(&h.ID, &h.MonitorID, &h.Status, &h.LatencyMs, &h.HTTPCode, &h.Message, &h.Important, &h.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// HeartbeatsSince returns heartbeats of a monitor since t (oldest first), capped by limit.
func (s *Store) HeartbeatsSince(ctx context.Context, monitorID int64, since time.Time, limit int) ([]model.Heartbeat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, monitor_id, status, latency_ms, http_code, message, important, created_at
		FROM heartbeats WHERE monitor_id=? AND created_at>=? ORDER BY created_at DESC, id DESC LIMIT ?`, monitorID, since.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Heartbeat
	for rows.Next() {
		var h model.Heartbeat
		if err := rows.Scan(&h.ID, &h.MonitorID, &h.Status, &h.LatencyMs, &h.HTTPCode, &h.Message, &h.Important, &h.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// Events returns important heartbeats (status changes), newest first.
func (s *Store) Events(ctx context.Context, monitorID int64, limit int) ([]model.Heartbeat, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, monitor_id, status, latency_ms, http_code, message, important, created_at
		FROM heartbeats WHERE monitor_id=? AND important=1 ORDER BY created_at DESC, id DESC LIMIT ?`, monitorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Heartbeat
	for rows.Next() {
		var h model.Heartbeat
		if err := rows.Scan(&h.ID, &h.MonitorID, &h.Status, &h.LatencyMs, &h.HTTPCode, &h.Message, &h.Important, &h.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SaveBatch writes heartbeats, hourly statistics and monitor states in one transaction.
func (s *Store) SaveBatch(ctx context.Context, beats []model.Heartbeat, states []model.MonitorState) error {
	if len(beats) == 0 && len(states) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(beats) > 0 {
		var sb strings.Builder
		args := make([]any, 0, len(beats)*7)
		sb.WriteString(`INSERT INTO heartbeats (monitor_id, status, latency_ms, http_code, message, important, created_at) VALUES `)
		type hourKey struct {
			id   int64
			hour time.Time
		}
		agg := map[hourKey]*model.Stats{}
		for i, b := range beats {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?,?,?,?,?,?,?)`)
			msg := b.Message
			if len(msg) > 500 {
				msg = msg[:500]
			}
			args = append(args, b.MonitorID, b.Status, b.LatencyMs, b.HTTPCode, msg, b.Important, b.CreatedAt.UTC())
			if b.Status != model.StatusUp && b.Status != model.StatusDown {
				continue
			}
			k := hourKey{b.MonitorID, b.CreatedAt.UTC().Truncate(time.Hour)}
			st := agg[k]
			if st == nil {
				st = &model.Stats{}
				agg[k] = st
			}
			if b.Status == model.StatusUp {
				st.Up++
				st.LatencySum += int64(b.LatencyMs)
				st.LatencyCnt++
			} else {
				st.Down++
			}
		}
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
		for k, st := range agg {
			if _, err := tx.ExecContext(ctx, `INSERT INTO stats_hourly (monitor_id, hour, up, down, latency_sum, latency_cnt)
				VALUES (?,?,?,?,?,?) ON DUPLICATE KEY UPDATE up=up+VALUES(up), down=down+VALUES(down),
				latency_sum=latency_sum+VALUES(latency_sum), latency_cnt=latency_cnt+VALUES(latency_cnt)`,
				k.id, k.hour, st.Up, st.Down, st.LatencySum, st.LatencyCnt); err != nil {
				return err
			}
		}
	}
	for _, st := range states {
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitor_state (monitor_id, last_status, last_stable, fail_count, down_count,
			down_notified, last_notified_at, down_since) VALUES (?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE
			last_status=VALUES(last_status), last_stable=VALUES(last_stable), fail_count=VALUES(fail_count),
			down_count=VALUES(down_count), down_notified=VALUES(down_notified), last_notified_at=VALUES(last_notified_at),
			down_since=VALUES(down_since)`,
			st.MonitorID, st.LastStatus, st.LastStable, st.FailCount, st.DownCount, st.DownNotified,
			nullTime(st.LastNotifiedAt), nullTime(st.DownSince)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// StatsSince returns aggregated stats per monitor since t (hour granularity).
func (s *Store) StatsSince(ctx context.Context, since time.Time) (map[int64]model.Stats, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT monitor_id, SUM(up), SUM(down), SUM(latency_sum), SUM(latency_cnt)
		FROM stats_hourly WHERE hour >= ? GROUP BY monitor_id`, since.UTC().Truncate(time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]model.Stats{}
	for rows.Next() {
		var id int64
		var st model.Stats
		if err := rows.Scan(&id, &st.Up, &st.Down, &st.LatencySum, &st.LatencyCnt); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

// Cleanup removes heartbeats older than retention (keeping status-change events 4x longer)
// and hourly stats older than a year. Deletes in chunks to avoid long locks.
func (s *Store) Cleanup(ctx context.Context, retention time.Duration) error {
	now := time.Now().UTC()
	queries := []struct {
		q   string
		arg time.Time
	}{
		{`DELETE FROM heartbeats WHERE created_at < ? AND important=0 LIMIT 5000`, now.Add(-retention)},
		{`DELETE FROM heartbeats WHERE created_at < ? LIMIT 5000`, now.Add(-4 * retention)},
		{`DELETE FROM stats_hourly WHERE hour < ? LIMIT 5000`, now.Add(-365 * 24 * time.Hour)},
	}
	for _, q := range queries {
		for {
			res, err := s.db.ExecContext(ctx, q.q, q.arg)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			if n < 5000 {
				break
			}
		}
	}
	return nil
}
