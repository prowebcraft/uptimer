package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
)

// dialect holds everything that differs between the supported databases.
// Queries are written with `?` placeholders and must not contain a literal `?`.
type dialect struct {
	name       string
	migrations string // directory inside migrationsFS
	numbered   bool   // $1, $2 placeholders and RETURNING instead of LastInsertId

	linkNotification string
	upsertStats      string
	upsertState      string

	cleanupBeats  string // unimportant heartbeats
	cleanupEvents string // all heartbeats
	cleanupStats  string
}

const (
	cleanupChunk = 5000

	insertStats = `INSERT INTO stats_hourly (monitor_id, hour, up, down, latency_sum, latency_cnt) VALUES (?,?,?,?,?,?) `
	insertState = `INSERT INTO monitor_state (monitor_id, last_status, last_stable, fail_count, down_count,
		down_notified, last_notified_at, down_since) VALUES (?,?,?,?,?,?,?,?) `
)

var mysqlDialect = &dialect{
	name:             "mysql",
	migrations:       "migrations/mysql",
	linkNotification: `INSERT IGNORE INTO monitor_notifications(monitor_id, notification_id) VALUES (?,?)`,
	upsertStats: insertStats + `ON DUPLICATE KEY UPDATE up=up+VALUES(up), down=down+VALUES(down),
		latency_sum=latency_sum+VALUES(latency_sum), latency_cnt=latency_cnt+VALUES(latency_cnt)`,
	upsertState: insertState + `ON DUPLICATE KEY UPDATE
		last_status=VALUES(last_status), last_stable=VALUES(last_stable), fail_count=VALUES(fail_count),
		down_count=VALUES(down_count), down_notified=VALUES(down_notified), last_notified_at=VALUES(last_notified_at),
		down_since=VALUES(down_since)`,
	cleanupBeats:  `DELETE FROM heartbeats WHERE created_at < ? AND important=FALSE LIMIT ?`,
	cleanupEvents: `DELETE FROM heartbeats WHERE created_at < ? LIMIT ?`,
	cleanupStats:  `DELETE FROM stats_hourly WHERE hour < ? LIMIT ?`,
}

// PostgreSQL has no DELETE ... LIMIT, so chunks are selected by ctid. ARRAY() makes the planner
// evaluate the subquery once and use a TID scan.
var postgresDialect = &dialect{
	name:       "postgres",
	migrations: "migrations/postgres",
	numbered:   true,
	linkNotification: `INSERT INTO monitor_notifications(monitor_id, notification_id) VALUES (?,?)
		ON CONFLICT DO NOTHING`,
	upsertStats: insertStats + `ON CONFLICT (monitor_id, hour) DO UPDATE SET
		up=stats_hourly.up+EXCLUDED.up, down=stats_hourly.down+EXCLUDED.down,
		latency_sum=stats_hourly.latency_sum+EXCLUDED.latency_sum,
		latency_cnt=stats_hourly.latency_cnt+EXCLUDED.latency_cnt`,
	upsertState: insertState + `ON CONFLICT (monitor_id) DO UPDATE SET
		last_status=EXCLUDED.last_status, last_stable=EXCLUDED.last_stable, fail_count=EXCLUDED.fail_count,
		down_count=EXCLUDED.down_count, down_notified=EXCLUDED.down_notified,
		last_notified_at=EXCLUDED.last_notified_at, down_since=EXCLUDED.down_since`,
	cleanupBeats: `DELETE FROM heartbeats WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM heartbeats WHERE created_at < ? AND important=FALSE LIMIT ?))`,
	cleanupEvents: `DELETE FROM heartbeats WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM heartbeats WHERE created_at < ? LIMIT ?))`,
	cleanupStats: `DELETE FROM stats_hourly WHERE ctid = ANY(ARRAY(
		SELECT ctid FROM stats_hourly WHERE hour < ? LIMIT ?))`,
}

// dialectFor picks the database by DSN: postgres:// and postgresql:// URLs mean PostgreSQL,
// anything else is a go-sql-driver/mysql DSN.
func dialectFor(dsn string) *dialect {
	scheme, _, ok := strings.Cut(dsn, "://")
	if ok && (strings.EqualFold(scheme, "postgres") || strings.EqualFold(scheme, "postgresql")) {
		return postgresDialect
	}
	return mysqlDialect
}

// open creates a connection pool without connecting.
func (d *dialect) open(dsn string) (*sql.DB, error) {
	if d == postgresDialect {
		return openPostgres(dsn)
	}
	return openMySQL(dsn)
}

func openMySQL(dsn string) (*sql.DB, error) {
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
	return sql.Open("mysql", cfg.FormatDSN())
}

func openPostgres(dsn string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DB_DSN: %w", err)
	}
	// Batch inserts produce a distinct statement per batch size: keep the per-connection cache small.
	cfg.StatementCacheCapacity = min(cfg.StatementCacheCapacity, 64)
	return stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(_ context.Context, c *pgx.Conn) error {
		// Return timestamps in UTC, like the MySQL driver does, instead of the process time zone.
		c.TypeMap().RegisterType(&pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		return nil
	})), nil
}

// rebind converts `?` placeholders to the form the database expects.
func (d *dialect) rebind(q string) string {
	if !d.numbered {
		return q
	}
	var sb strings.Builder
	sb.Grow(len(q) + 32)
	n := 0
	for i := 0; i < len(q); i++ {
		if q[i] != '?' {
			sb.WriteByte(q[i])
			continue
		}
		n++
		sb.WriteByte('$')
		sb.WriteString(strconv.Itoa(n))
	}
	return sb.String()
}

// conn runs queries through the dialect. It wraps either *sql.DB or *sql.Tx.
type conn struct {
	q interface {
		ExecContext(context.Context, string, ...any) (sql.Result, error)
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}
	d *dialect
}

func (c conn) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return c.q.ExecContext(ctx, c.d.rebind(q), args...)
}

func (c conn) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return c.q.QueryContext(ctx, c.d.rebind(q), args...)
}

func (c conn) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return c.q.QueryRowContext(ctx, c.d.rebind(q), args...)
}

// insert adds a row and returns its generated id.
func (c conn) insert(ctx context.Context, table string, cols []string, args ...any) (int64, error) {
	q := `INSERT INTO ` + table + ` (` + strings.Join(cols, ", ") + `) VALUES (?` + strings.Repeat(",?", len(cols)-1) + `)`
	if c.d.numbered {
		var id int64
		err := c.queryRow(ctx, q+` RETURNING id`, args...).Scan(&id)
		return id, err
	}
	res, err := c.exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// update changes a row by id.
func (c conn) update(ctx context.Context, table string, cols []string, id int64, args ...any) error {
	q := `UPDATE ` + table + ` SET ` + strings.Join(cols, "=?, ") + `=? WHERE id=?`
	_, err := c.exec(ctx, q, append(args, id)...)
	return err
}
