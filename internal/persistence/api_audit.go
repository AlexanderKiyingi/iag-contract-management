package persistence

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/alvor-technologies/iag-platform-go/db"
)

// contract_api_audit writes are batched: the middleware records a row for
// every request, GETs included, and an INSERT per request made every read a
// commit on the primary (and put that commit on the request path).
// LogAPIRequest now queues the row and a BatchWriter COPYs the queue once a
// second, so a read replica can take read traffic without the primary still
// paying a write per read. Up to one second of rows is lost if the process
// dies without CloseAudit; the table is operational monitoring, not a
// security ledger. Reads stay on the primary pool because the monitoring
// screens expect to see recent rows.
var apiAuditColumns = []string{"logged_at", "method", "path", "status_code", "user_name", "duration_ms", "client_ip"}

func newAPIAuditWriter(pool *pgxpool.Pool) *platformdb.BatchWriter {
	return platformdb.NewBatchWriter(pool, platformdb.BatchConfig{
		Table:   pgx.Identifier{"contract_api_audit"},
		Columns: apiAuditColumns,
		OnError: func(err error, rows int) {
			slog.Warn("api audit batch lost", "table", "contract_api_audit", "rows", rows, "err", err)
		},
	})
}

// LogAPIRequest queues one audit row. It never blocks and never fails the
// request; a full queue drops the row (counted by the writer).
func (p *Postgres) LogAPIRequest(_ context.Context, method, path string, statusCode int, userName string, durationMs int, clientIP string) error {
	if p == nil {
		return nil
	}
	p.apiAudit.Add(time.Now().UTC(), method, path, int32(statusCode), userName, int32(durationMs), clientIP)
	return nil
}

// CloseAudit flushes queued contract_api_audit rows. Call it after the HTTP
// server has drained and before the pool closes. It does not close the pool.
func (p *Postgres) CloseAudit(ctx context.Context) error {
	if p == nil {
		return nil
	}
	return p.apiAudit.Close(ctx)
}

func (p *Postgres) ListAPIAuditLogs(ctx context.Context, limit int) ([]map[string]any, int, error) {
	if p == nil || p.Pool == nil {
		return nil, 0, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// Bounded: contract_api_audit takes a row per API request, so an
	// unqualified COUNT(*) is a full scan of the fastest-growing table in the
	// service, run to put a number beside at most 200 rows.
	total, _, err := platformdb.CountBounded(ctx, p.Pool, platformdb.DefaultCountCap,
		"FROM contract_api_audit")
	if err != nil {
		return nil, 0, err
	}
	rows, err := p.Pool.Query(ctx, `
		SELECT method, path, status_code, user_name, duration_ms, logged_at, client_ip
		FROM contract_api_audit ORDER BY logged_at DESC LIMIT $1
	`, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var method, path, user, ip string
		var status, dur int
		var at time.Time
		if err := rows.Scan(&method, &path, &status, &user, &dur, &at, &ip); err != nil {
			return nil, 0, err
		}
		out = append(out, map[string]any{
			"method": method, "path": path, "status": status,
			"user": user, "duration_ms": dur, "logged_at": at, "client_ip": ip,
		})
	}
	return out, total, rows.Err()
}

func (p *Postgres) APIMonitoringSummary(ctx context.Context) (map[string]any, error) {
	if p == nil || p.Pool == nil {
		return map[string]any{"requests_24h": 0, "errors_24h": 0, "avg_duration_ms": 0}, nil
	}
	var total24h, errors24h int
	var avgMs float64
	err := p.Pool.QueryRow(ctx, `
		SELECT
			COUNT(*)::int,
			COUNT(*) FILTER (WHERE status_code >= 400)::int,
			COALESCE(AVG(duration_ms), 0)
		FROM contract_api_audit
		WHERE logged_at >= NOW() - INTERVAL '24 hours'
	`).Scan(&total24h, &errors24h, &avgMs)
	if err != nil {
		return nil, err
	}
	var contracts int
	_ = p.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM contracts`).Scan(&contracts)
	return map[string]any{
		"requests_24h":    total24h,
		"errors_24h":      errors24h,
		"avg_duration_ms": avgMs,
		"contracts":       contracts,
	}, nil
}

func (p *Postgres) APIMonitoringActivity(ctx context.Context, limit int) ([]map[string]any, error) {
	items, _, err := p.ListAPIAuditLogs(ctx, limit)
	return items, err
}

func (p *Postgres) MonitoringSummaryWithBus(ctx context.Context, busEnabled bool) (map[string]any, error) {
	summary, err := p.APIMonitoringSummary(ctx)
	if err != nil {
		return nil, err
	}
	summary["event_bus_enabled"] = busEnabled
	return summary, nil
}
