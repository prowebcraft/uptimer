package store

import (
	"context"
	"io/fs"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"uptimer/internal/model"
)

func TestDialectFor(t *testing.T) {
	for dsn, want := range map[string]*dialect{
		"postgres://u:p@host:5432/db?sslmode=disable": postgresDialect,
		"postgresql://u:p@host/db":                    postgresDialect,
		"PostgreSQL://u:p@host/db":                    postgresDialect,
		"u:p@tcp(host:3306)/db":                       mysqlDialect,
		"u:postgres://x@tcp(host:3306)/db":            mysqlDialect,
	} {
		if got := dialectFor(dsn); got != want {
			t.Errorf("%s: got %s, want %s", dsn, got.name, want.name)
		}
	}
}

func TestRebind(t *testing.T) {
	const q = `UPDATE t SET a=?, b=? WHERE id=?`
	if got := mysqlDialect.rebind(q); got != q {
		t.Errorf("mysql: %s", got)
	}
	if got, want := postgresDialect.rebind(q), `UPDATE t SET a=$1, b=$2 WHERE id=$3`; got != want {
		t.Errorf("postgres: got %s, want %s", got, want)
	}
}

func TestCleanMessage(t *testing.T) {
	if got := cleanMessage("a\x00b\xffc"); got != "abc" {
		t.Errorf("got %q", got)
	}
	// 2-byte runes shifted by one byte: the cut lands in the middle of a rune.
	if got := cleanMessage("x" + strings.Repeat("я", 300)); !utf8.ValidString(got) || len(got) != 499 {
		t.Errorf("len=%d valid=%v", len(got), utf8.ValidString(got))
	}
}

// Every migration must exist for both databases, otherwise their schemas diverge.
func TestMigrationsMatch(t *testing.T) {
	names := func(d *dialect) (out []string) {
		files, err := fs.Glob(migrationsFS, d.migrations+"/*.sql")
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			out = append(out, path.Base(f))
		}
		return out
	}
	my, pg := names(mysqlDialect), names(postgresDialect)
	if len(my) == 0 || !slices.Equal(my, pg) {
		t.Fatalf("mysql %v, postgres %v", my, pg)
	}
}

// Integration tests need a disposable database: TEST_POSTGRES_DSN and/or TEST_MYSQL_DSN.
func TestIntegrationPostgres(t *testing.T) { testStore(t, os.Getenv("TEST_POSTGRES_DSN")) }
func TestIntegrationMySQL(t *testing.T)    { testStore(t, os.Getenv("TEST_MYSQL_DSN")) }

func testStore(t *testing.T, dsn string) {
	if dsn == "" {
		t.Skip("test database DSN is not set")
	}
	// Timestamps must come back in UTC whatever the process time zone is.
	local := time.Local
	time.Local = time.FixedZone("test", 5*3600)
	t.Cleanup(func() { time.Local = local })

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	equal := func(what string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s:\n got %+v\nwant %+v", what, got, want)
		}
	}
	count := func(table string) (n int) {
		t.Helper()
		must(s.queryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n))
		return n
	}
	tables := []string{"monitors", "heartbeats", "stats_hourly", "notifications", "monitor_notifications", "monitor_state"}
	for _, table := range tables {
		if count(table) > 0 {
			t.Fatalf("table %s is not empty: refusing to run against a database in use", table)
		}
	}
	defer func() {
		for _, table := range tables {
			if _, err := s.exec(ctx, `DELETE FROM `+table); err != nil {
				t.Error(err)
			}
		}
	}()
	must(s.migrate(ctx)) // second run is a no-op
	equal("migrations", count("schema_migrations"), 1)

	// Notifications.
	n1 := &model.Notification{Name: "a", BotToken: "t", ChatID: "-100", ThreadID: 1 << 40, Silent: true}
	n2 := &model.Notification{Name: "b", BotToken: "t", ChatID: "2", IsDefault: true}
	must(s.SaveNotification(ctx, n1))
	must(s.SaveNotification(ctx, n2))
	if n1.ID == 0 || n1.ID == n2.ID {
		t.Fatalf("ids: %d, %d", n1.ID, n2.ID)
	}
	n1.Name = "a2"
	must(s.SaveNotification(ctx, n1))
	gotN, err := s.GetNotification(ctx, n1.ID)
	must(err)
	equal("notification", gotN, n1)
	list, err := s.ListNotifications(ctx)
	must(err)
	equal("notifications", list, []*model.Notification{n1, n2})

	// Monitors.
	m := &model.Monitor{Name: "Сайт 🚀", Type: model.TypeHTTP, URL: "https://example.com/?a=1", Method: "POST",
		Headers: map[string]string{"X-A": "1?"}, Body: `{"q":"?"}`, IntervalSec: 10, TimeoutSec: 5, RetryIntervalSec: 3,
		MaxRetries: 2, AcceptedCodes: "200", Keyword: "ok?", KeywordInvert: true,
		ExpectHeaders: []model.HeaderExpect{{Name: "Server", Op: "exists"}}, IgnoreTLS: true, MaxRedirects: 4,
		VLESSLink: "vless://x", Active: true, NotifyCooldownSec: 7, ResendEvery: 8, NotifyOnRecovery: true,
		NotificationIDs: []int64{n1.ID, n1.ID}} // the duplicate link must be ignored
	must(s.SaveMonitor(ctx, m))
	m.NotificationIDs = []int64{n1.ID}
	checkMonitor := func() {
		t.Helper()
		got, err := s.GetMonitor(ctx, m.ID)
		must(err)
		if d := time.Since(got.CreatedAt); d < -time.Minute || d > time.Minute || got.CreatedAt.Location() != time.UTC {
			t.Fatalf("created_at: %v", got.CreatedAt)
		}
		m.CreatedAt, m.UpdatedAt = got.CreatedAt, got.UpdatedAt
		equal("monitor", got, m)
	}
	checkMonitor()
	m.Name, m.Headers, m.ExpectHeaders, m.KeywordRegex, m.NotificationIDs = "renamed", nil, nil, true, []int64{n2.ID}
	must(s.SaveMonitor(ctx, m))
	checkMonitor()
	must(s.SetMonitorActive(ctx, m.ID, false))
	m.Active = false
	checkMonitor()
	monitors, err := s.ListMonitors(ctx)
	must(err)
	equal("monitors", monitors, []*model.Monitor{m})
	if _, err := s.GetMonitor(ctx, m.ID+1000); err != ErrNotFound {
		t.Fatalf("missing monitor: %v", err)
	}

	// Heartbeats, statistics and state.
	hour := time.Now().UTC().Truncate(time.Hour)
	beat := func(at time.Time, st model.Status, important bool, msg string) model.Heartbeat {
		return model.Heartbeat{MonitorID: m.ID, Status: st, LatencyMs: 100, HTTPCode: 200, Message: msg, Important: important, CreatedAt: at}
	}
	st := model.MonitorState{MonitorID: m.ID, LastStatus: model.StatusUnknown, LastStable: model.StatusUp}
	must(s.SaveBatch(ctx, []model.Heartbeat{
		beat(hour, model.StatusUp, true, "up"),
		beat(hour.Add(time.Second), model.StatusPending, false, "bad \x00\xff bytes"),
	}, []model.MonitorState{st}))
	st = model.MonitorState{MonitorID: m.ID, LastStatus: model.StatusDown, LastStable: model.StatusDown, FailCount: 1,
		DownCount: 2, DownNotified: true, LastNotifiedAt: hour, DownSince: hour.Add(2 * time.Second)}
	must(s.SaveBatch(ctx, []model.Heartbeat{
		beat(hour.Add(2*time.Second), model.StatusDown, true, "down"),
		beat(hour.Add(3*time.Second), model.StatusUp, false, "up again"),
	}, []model.MonitorState{st}))

	states, err := s.LoadStates(ctx)
	must(err)
	equal("state", states, map[int64]*model.MonitorState{m.ID: &st})
	stats, err := s.StatsSince(ctx, hour)
	must(err)
	equal("stats", stats, map[int64]model.Stats{m.ID: {Up: 2, Down: 1, LatencySum: 200, LatencyCnt: 2}})

	messages := func(beats []model.Heartbeat, err error) (out []string) {
		t.Helper()
		must(err)
		for _, b := range beats {
			if b.CreatedAt.Location() != time.UTC || b.CreatedAt.Before(hour) || b.LatencyMs != 100 || b.HTTPCode != 200 {
				t.Fatalf("heartbeat: %+v", b)
			}
			out = append(out, b.Message)
		}
		return out
	}
	equal("recent", messages(s.RecentHeartbeats(ctx, m.ID, 3)), []string{"bad  bytes", "down", "up again"})
	equal("since", messages(s.HeartbeatsSince(ctx, m.ID, hour.Add(2*time.Second), 10)), []string{"down", "up again"})
	equal("events", messages(s.Events(ctx, m.ID, 10)), []string{"down", "up"})

	// Cleanup: more than one chunk of old heartbeats; an event outlives them until 4x retention.
	day := 24 * time.Hour
	for range 6 {
		old := make([]model.Heartbeat, 1000)
		for i := range old {
			old[i] = beat(hour.Add(-2*day), model.StatusUp, false, "old")
		}
		must(s.SaveBatch(ctx, old, nil))
	}
	must(s.SaveBatch(ctx, []model.Heartbeat{
		beat(hour.Add(-2*day), model.StatusUp, true, "old event"),
		beat(hour.Add(-5*day), model.StatusUp, true, "expired event"),
		beat(hour.Add(-400*day), model.StatusUp, false, "expired stats"),
	}, nil))
	must(s.Cleanup(ctx, day))
	equal("heartbeats after cleanup", count("heartbeats"), 5)
	equal("stats after cleanup", count("stats_hourly"), 3)

	must(s.DeleteNotification(ctx, n2.ID))
	equal("links", count("monitor_notifications"), 0)
	must(s.DeleteMonitor(ctx, m.ID))
	for _, table := range []string{"monitors", "heartbeats", "stats_hourly", "monitor_state"} {
		equal(table+" after delete", count(table), 0)
	}
}
