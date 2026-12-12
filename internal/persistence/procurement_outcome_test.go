package persistence_test

import (
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

func TestRequisitionProcurementOutcome(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()

	rq := models.NewRequisition(models.NewGovID("GRQ"), "REQ-PO-1", "Survey works", 12_000_000, testApprover("pm@iag.test"), "2026-12-10")
	created, err := gs.CreateRequisition(ctx, rq)
	if err != nil {
		t.Fatal(err)
	}
	if created.ProcurementStatus != "" {
		t.Fatalf("new requisition has procurement status %q", created.ProcurementStatus)
	}

	marked, err := gs.MarkRequisitionAwaitingProcurement(ctx, created.ID)
	if err != nil || marked.ProcurementStatus != models.ProcurementAwaiting {
		t.Fatalf("mark awaiting: %v %+v", err, marked)
	}

	// Decision addressed by requisition number, as procurement sends it.
	got, err := gs.SetRequisitionProcurementOutcome(ctx, persistence.ProcurementOutcome{
		Ref: "REQ-PO-1", Status: models.ProcurementRejected, ProcurementRequisitionID: "p-9",
		ProcurementDocNo: "PR-2026-0009", DecidedBy: "gm@iag.test", Note: "no budget",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ProcurementStatus != models.ProcurementRejected || got.ProcurementNote != "no budget" ||
		got.ProcurementDocNo != "PR-2026-0009" || got.ProcurementDecidedAt == nil {
		t.Fatalf("outcome not stored: %+v", got)
	}

	// A late "awaiting" mark (the HTTP path racing the event) must not
	// overwrite the decision.
	again, err := gs.MarkRequisitionAwaitingProcurement(ctx, created.ID)
	if err != nil || again.ProcurementStatus != models.ProcurementRejected {
		t.Fatalf("awaiting overwrote a decision: %v %+v", err, again)
	}

	// Re-approval after resubmission replaces the earlier decision.
	got, err = gs.SetRequisitionProcurementOutcome(ctx, persistence.ProcurementOutcome{
		Ref: created.ID, Status: models.ProcurementApproved, DecidedBy: "ceo@iag.test",
	})
	if err != nil || got.ProcurementStatus != models.ProcurementApproved || got.ProcurementNote != "" {
		t.Fatalf("re-approval: %v %+v", err, got)
	}

	if _, err := gs.SetRequisitionProcurementOutcome(ctx, persistence.ProcurementOutcome{Ref: "NOPE", Status: models.ProcurementApproved}); err != persistence.ErrGovNotFound {
		t.Fatalf("want ErrGovNotFound, got %v", err)
	}
}
