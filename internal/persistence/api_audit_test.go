package persistence_test

import (
	"context"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

func TestAPIAuditWithoutConnectIsInert(t *testing.T) {
	var nilPG *persistence.Postgres
	if err := nilPG.LogAPIRequest(context.Background(), "GET", "/", 200, "", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := nilPG.CloseAudit(context.Background()); err != nil {
		t.Fatal(err)
	}
	nilPG.Close()
	pg := &persistence.Postgres{}
	if err := pg.LogAPIRequest(context.Background(), "GET", "/", 200, "", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := pg.CloseAudit(context.Background()); err != nil {
		t.Fatal(err)
	}
	pg.Close()
}
