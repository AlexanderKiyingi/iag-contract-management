package persistence_test

import (
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

func TestClientErrorLog(t *testing.T) {
	gs, ctx, done := govTestStore(t)
	defer done()
	if _, err := gs.Pool().Exec(ctx, "TRUNCATE TABLE gov_client_errors"); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	for _, m := range []string{"first", "second", "third"} {
		if _, err := gs.RecordClientError(ctx, models.ClientError{User: "ann", Area: "Contracts", Action: "Save contract", Message: m, Status: 400}); err != nil {
			t.Fatalf("record %s: %v", m, err)
		}
	}
	got, err := gs.ListClientErrors(ctx, 2)
	if err != nil || len(got) != 2 || got[0].Message != "third" || got[1].Message != "second" || got[0].User != "ann" || got[0].Status != 400 {
		t.Fatalf("list: %+v %v", got, err)
	}
}
