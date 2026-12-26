package persistence_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// restoreSeedMatrix puts the stored and live matrix back to the migration-026
// seed. Gov tables are truncated by govTestStore, so nothing is in flight.
func restoreSeedMatrix(t *testing.T, gs *persistence.GovStore) {
	t.Helper()
	ctx := t.Context()
	// Each write reloads; until every chain is back that reload can fail, so
	// only the final state is checked.
	for _, c := range models.DefaultGovernanceChains() {
		_, _ = gs.ReplaceApprovalChain(ctx, c)
	}
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatalf("restore seed matrix: %v", err)
	}
	if stored, _ := gs.ListApprovalChains(ctx); !reflect.DeepEqual(stored, models.DefaultGovernanceChains()) {
		t.Fatal("restore seed matrix: stored matrix still differs")
	}
	models.ResetGovernanceChains()
}

func TestApprovalMatrix_SeedLoadsAndMatchesTodaysStages(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer models.ResetGovernanceChains()

	stored, err := gs.ListApprovalChains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, models.DefaultGovernanceChains()) {
		t.Fatalf("stored matrix differs from the seed:\n got %+v\nwant %+v", stored, models.DefaultGovernanceChains())
	}
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatalf("load: %v", err)
	}
	if !reflect.DeepEqual(models.GovernanceChains(), models.DefaultGovernanceChains()) {
		t.Fatal("live matrix differs from the seed after load")
	}
	pay, _ := models.GovernanceChain(models.ChainGovPayment)
	want := []string{"PM Approval", "Finance Review", "Payment Authorization", "Paid"}
	if !reflect.DeepEqual(pay.DeskKeys(), want) || pay.TerminalLabel != "Paid" {
		t.Fatalf("payment chain = %v / %q", pay.DeskKeys(), pay.TerminalLabel)
	}
}

func TestApprovalMatrix_PutValidatesAndRefusesStructuralEditsInFlight(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer restoreSeedMatrix(t, gs)

	seed, _ := models.GovernanceChain(models.ChainGovRequisition)

	// Validation happens before any write.
	bad := seed
	bad.Desks = append([]models.GovApprovalDesk(nil), seed.Desks...)
	bad.Desks[1].RequiredPerm = ""
	if _, err := gs.ReplaceApprovalChain(ctx, bad); !errors.Is(err, models.ErrGovChainInvalid) {
		t.Fatalf("missing permission: %v, want ErrGovChainInvalid", err)
	}
	bad.Desks[1].RequiredPerm = "contracts.approve_requisition_department_head"
	bad.Desks[1].RolePatterns = []string{"(unclosed"}
	if _, err := gs.ReplaceApprovalChain(ctx, bad); !errors.Is(err, models.ErrGovChainInvalid) {
		t.Fatalf("bad pattern: %v, want ErrGovChainInvalid", err)
	}
	if _, err := gs.ReplaceApprovalChain(ctx, models.GovApprovalChain{ChainKey: "gov.nope", Desks: seed.Desks}); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("unknown chain: %v, want not found", err)
	}
	if stored, _ := gs.GetApprovalChain(ctx, models.ChainGovRequisition); !reflect.DeepEqual(*stored, seed) {
		t.Fatal("a refused PUT changed the stored chain")
	}

	// A requisition in flight.
	rq := models.NewRequisition(models.NewGovID("GREQ"), "REQ-MX-1", "Matrix", 1, testApprover("pm"), "now")
	if _, err := gs.CreateRequisition(ctx, rq); err != nil {
		t.Fatal(err)
	}
	if n, err := gs.ApprovalChainInFlight(ctx, models.ChainGovRequisition); err != nil || n != 1 {
		t.Fatalf("in flight = %d, %v", n, err)
	}

	// Removing a desk is structural: refused.
	cut := seed
	cut.Desks = append([]models.GovApprovalDesk{}, seed.Desks[0], seed.Desks[1], seed.Desks[3])
	if _, err := gs.ReplaceApprovalChain(ctx, cut); !errors.Is(err, persistence.ErrGovChainInFlight) {
		t.Fatalf("removing a desk in flight: %v, want ErrGovChainInFlight", err)
	}
	// So is renaming one.
	renamed := seed
	renamed.Desks = append([]models.GovApprovalDesk(nil), seed.Desks...)
	renamed.Desks[2].Desk = "Finance Office"
	if _, err := gs.ReplaceApprovalChain(ctx, renamed); !errors.Is(err, persistence.ErrGovChainInFlight) {
		t.Fatalf("renaming a desk in flight: %v, want ErrGovChainInFlight", err)
	}

	// Tightening a desk keeps the sequence: allowed, and live at once.
	tight := seed
	tight.Desks = append([]models.GovApprovalDesk(nil), seed.Desks...)
	tight.Desks[2].RolePatterns = []string{"^finance$"}
	tight.Desks[2].Label = "Finance (CFO office)"
	saved, err := gs.ReplaceApprovalChain(ctx, tight)
	if err != nil {
		t.Fatalf("non-structural edit in flight: %v", err)
	}
	if saved.Desks[2].RolePatterns[0] != "^finance$" {
		t.Fatalf("saved = %+v", saved.Desks[2])
	}
	if live, _ := models.GovernanceChain(models.ChainGovRequisition); live.Desks[2].Label != "Finance (CFO office)" {
		t.Fatal("the edit is not live without a reload")
	}

	// Once nothing is in flight the structural edit goes through.
	stored, _ := gs.GetRequisition(ctx, rq.ID)
	stored.Status = "Rejected"
	if _, err := gs.UpdateRequisition(ctx, *stored, stored.Stage, "Pending Approval"); err != nil {
		t.Fatal(err)
	}
	if _, err := gs.ReplaceApprovalChain(ctx, cut); err != nil {
		t.Fatalf("removing a desk with nothing in flight: %v", err)
	}
	if live, _ := models.GovernanceChain(models.ChainGovRequisition); len(live.Desks) != 3 {
		t.Fatalf("live desks = %v", live.DeskKeys())
	}
}

func TestApprovalMatrix_ReloadAppliesDatabaseEditWithoutRestart(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer restoreSeedMatrix(t, gs)
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatal(err)
	}

	// Someone edits the matrix directly (or on another instance).
	if _, err := gs.Pool().Exec(ctx, `
		UPDATE contracts.gov_approval_desks SET required_perm = 'contracts.approve_requisition_management'
		WHERE chain_key = 'gov.requisition' AND desk = 'Department Head'`); err != nil {
		t.Fatal(err)
	}
	holder := testApprover("dh@iag.test")
	holder.HasPerm = func(c string) bool { return c == "contracts.approve_requisition_department_head" }

	rq := models.NewRequisition("R-1", "N-1", "T", 1, testApprover("pm"), "now")
	before := rq
	before.Approvals = append([]models.VariationApproval(nil), rq.Approvals...)
	if _, err := before.Advance(holder, "now"); err != nil {
		t.Fatalf("before reload the old permission still signs: %v", err)
	}
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatal(err)
	}
	var sf *models.StageForbiddenError
	if _, err := rq.Advance(holder, "now"); !errors.As(err, &sf) || sf.Perm != "contracts.approve_requisition_management" {
		t.Fatalf("after reload: %v, want the new permission required", err)
	}

	// A broken stored matrix is refused and the live one kept.
	if _, err := gs.Pool().Exec(ctx, `
		UPDATE contracts.gov_approval_desks SET required_perm = ''
		WHERE chain_key = 'gov.payment' AND desk = 'Paid'`); err != nil {
		t.Fatal(err)
	}
	if err := gs.LoadApprovalChains(ctx); !errors.Is(err, models.ErrGovChainInvalid) {
		t.Fatalf("loading a broken matrix: %v", err)
	}
	if pay, _ := models.GovernanceChain(models.ChainGovPayment); pay.Desks[3].RequiredPerm != "contracts.approve_payment_paid" {
		t.Fatal("a failed load replaced the live matrix")
	}

	// Empty tables (the boot fail-safe): refused, live matrix kept, still strict.
	if _, err := gs.Pool().Exec(ctx, `DELETE FROM contracts.gov_approval_desks`); err != nil {
		t.Fatal(err)
	}
	if err := gs.LoadApprovalChains(ctx); err == nil {
		t.Fatal("loading an empty matrix succeeded")
	}
	for _, c := range models.GovernanceChains() {
		for _, d := range c.Desks {
			if d.RequiredPerm == "" {
				t.Fatalf("%s/%s lost its permission", c.ChainKey, d.Desk)
			}
		}
	}
}
