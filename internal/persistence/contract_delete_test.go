package persistence_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// A governance contract can be deleted only before approval and before
// anything is recorded against it; otherwise it is terminated or closed,
// because finance, procurement, CRM and PM hold it.
func TestDeleteGovContractOnlyWhileUnused(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()

	mk := func(number string, status models.GovStatus) *models.GovContract {
		c, err := gs.CreateContract(ctx, models.GovContract{
			ID: models.NewGovID("GCT"), Number: number, Name: number, Contractor: "Acme",
			Value: 1_000_000, Status: status,
		})
		if err != nil {
			t.Fatalf("create %s: %v", number, err)
		}
		return c
	}
	refused := func(err error, want string) {
		t.Helper()
		var r *models.RefusedError
		if !errors.As(err, &r) || !strings.Contains(r.Msg, want) {
			t.Fatalf("err = %v, want a refusal mentioning %q", err, want)
		}
	}

	// A draft with only a milestone: deletes, and the milestone goes with it.
	draft := mk("GC-DEL-1", models.GovDraft)
	if _, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: draft.ID, Name: "M1", Status: models.MSPending}); err != nil {
		t.Fatal(err)
	}
	if err := gs.DeleteContract(ctx, "GC-DEL-1"); err != nil {
		t.Fatalf("delete draft: %v", err)
	}
	if _, err := gs.GetContract(ctx, draft.ID); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("draft still there: %v", err)
	}

	// Active: refused, whatever is attached.
	mk("GC-DEL-2", models.GovActive)
	refused(gs.DeleteContract(ctx, "GC-DEL-2"), "Terminate or close it instead")

	// A draft with a payment: refused.
	paid := mk("GC-DEL-3", models.GovDraft)
	m, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: paid.ID, Name: "M1", Value: 100, Status: models.MSPending})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gs.CreatePayment(ctx, models.NewPayment(models.NewGovID("GPAY"), m.ID, paid.ID, 100, 0)); err != nil {
		t.Fatal(err)
	}
	refused(gs.DeleteContract(ctx, paid.ID), "1 payment(s)")
	if _, err := gs.GetContract(ctx, paid.ID); err != nil {
		t.Fatalf("refused contract was deleted anyway: %v", err)
	}

	if err := gs.DeleteContract(ctx, "GC-NOPE"); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("missing contract: %v", err)
	}
}
