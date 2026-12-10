package persistence

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Rows queued by LogAPIRequest reach contract_api_audit by CloseAudit at the
// latest, stamped with the request time rather than the flush time.
//
// It builds the store on a plain pool and applies only the audit table's own
// migration, so it does not depend on the rest of the migration chain.
//
// Needs a database: TEST_DATABASE_URL=... go test ./internal/persistence
func TestLogAPIRequestIsBatchedAndFlushedOnClose(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer pool.Close()
	ddl, err := migrationFS.ReadFile("migrations/003_api_audit.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(ddl)); err != nil {
		t.Fatalf("create contract_api_audit: %v", err)
	}

	marker := "/__audit_batch_probe/" + time.Now().Format("150405.000000")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM contract_api_audit WHERE path = $1`, marker)
	})

	pg := &Postgres{Pool: pool, apiAudit: newAPIAuditWriter(pool)}
	before := time.Now().Add(-time.Second)
	for i := 0; i < 250; i++ {
		if err := pg.LogAPIRequest(ctx, "GET", marker, 200, "probe", i, "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := pg.CloseAudit(ctx); err != nil {
		t.Fatal(err)
	}

	var n int
	var oldest time.Time
	if err := pool.QueryRow(ctx,
		`SELECT count(*), min(logged_at) FROM contract_api_audit WHERE path = $1`, marker,
	).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != 250 {
		t.Fatalf("rows after CloseAudit = %d, want 250", n)
	}
	if oldest.Before(before) {
		t.Fatalf("logged_at %v predates the requests (%v)", oldest, before)
	}
}
