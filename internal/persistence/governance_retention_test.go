package persistence_test

// Retention held and released against a real PostgreSQL (TEST_DATABASE_URL,
// skipped when unset, like the governance smoke test).

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

func TestRetentionRelease_HeldAndOverRelease(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()

	c, err := gs.CreateContract(ctx, models.GovContract{
		ID: models.NewGovID("GCT"), Number: "GC-RET-001", Name: "Retention works",
		Contractor: "Acme Builders", Value: 100_000_000, Retention: 10, Status: models.GovActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := gs.CreateMilestone(ctx, models.GovMilestone{
		ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "Foundations", Value: 20_000_000, Status: models.MSPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := models.NewPayment(models.NewGovID("GPAY"), m.ID, c.ID, m.Value, c.Retention)
	if p.RetentionAmount() != 2_000_000 || p.Payable+p.RetentionAmount() != p.Amount {
		t.Fatalf("retention %d payable %d", p.RetentionAmount(), p.Payable)
	}
	if _, err := gs.CreatePayment(ctx, p); err != nil {
		t.Fatal(err)
	}
	pays := func() []models.GovPayment { l, _ := gs.ListPayments(ctx, c.ID, ""); return l }
	if got := models.RetentionHeld(*c, pays(), nil, ""); got != 0 {
		t.Fatalf("held before authorization = %d, want 0", got)
	}
	stored, _ := gs.GetPayment(ctx, p.ID)
	for i := 1; i <= 3; i++ { // up to and including Payment Authorization
		if _, _, _, err := stored.Advance(testApprover(fmt.Sprintf("approver-%d", i)), "now"); err != nil {
			t.Fatal(err)
		}
		if _, err := gs.UpdatePayment(ctx, *stored, stored.Stage-1); err != nil {
			t.Fatal(err)
		}
	}
	release := func(amt int64) (*models.GovRetentionRelease, error) {
		var out *models.GovRetentionRelease
		err := gs.InTx(ctx, func(ctx context.Context) error {
			r, err := gs.ReleaseRetention(ctx, *c, func(held func(string) int64) (*models.GovRetentionRelease, error) {
				if amt > held("") {
					return nil, &models.RefusedError{Msg: "over"}
				}
				return &models.GovRetentionRelease{ID: models.NewGovID("GRET"), ContractID: c.ID, Amount: amt, Reason: "accepted", ReleasedBy: "x"}, nil
			})
			out = r
			return err
		})
		return out, err
	}
	if _, err := release(2_500_000); err == nil {
		t.Fatal("released more than held")
	}
	if _, err := release(1_500_000); err != nil {
		t.Fatalf("release 1.5M: %v", err)
	}
	var refused *models.RefusedError
	if _, err := release(600_000); !errors.As(err, &refused) {
		t.Fatalf("release past what remains: err = %v, want refusal", err)
	}
	if _, err := release(500_000); err != nil {
		t.Fatalf("release the rest: %v", err)
	}
	rels, _ := gs.ListRetentionReleases(ctx, c.ID)
	if len(rels) != 2 || models.RetentionHeld(*c, pays(), rels, "") != 0 {
		t.Fatalf("releases = %d, held = %d", len(rels), models.RetentionHeld(*c, pays(), rels, ""))
	}
}
