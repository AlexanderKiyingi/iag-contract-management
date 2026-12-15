package persistence_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

func wantRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var r *models.RefusedError
	if !errors.As(err, &r) || !strings.Contains(r.Msg, want) {
		t.Fatalf("err = %v, want a refusal mentioning %q", err, want)
	}
}

// A budget line with money against it, or a requisition charged to it, stays.
func TestDeleteBudgetOnlyWhileUnused(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()

	if _, err := gs.UpsertBudget(ctx, models.GovBudget{Code: "BUD-COMMITTED", Approved: 100, Committed: 40}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, gs.DeleteBudget(ctx, "BUD-COMMITTED"), "budget line BUD-COMMITTED has UGX 40 committed; close it")

	// Closing keeps the line and its figures; a later save without a status
	// does not reopen it; reopening works and reports no change the second time.
	closed, changed, err := gs.SetBudgetStatus(ctx, "BUD-COMMITTED", models.BudgetClosed)
	if err != nil || !changed || closed.Status != models.BudgetClosed || closed.Committed != 40 {
		t.Fatalf("close: %+v changed=%v err=%v", closed, changed, err)
	}
	if _, changed, err := gs.SetBudgetStatus(ctx, "BUD-COMMITTED", models.BudgetClosed); err != nil || changed {
		t.Fatalf("second close: changed=%v err=%v", changed, err)
	}
	saved, err := gs.UpsertBudget(ctx, models.GovBudget{Code: "BUD-COMMITTED", Approved: 200, Committed: 40})
	if err != nil || saved.Status != models.BudgetClosed || saved.Approved != 200 {
		t.Fatalf("upsert without status: %+v err=%v", saved, err)
	}
	if b, _, err := gs.SetBudgetStatus(ctx, "BUD-COMMITTED", models.BudgetOpen); err != nil || b.Status != models.BudgetOpen {
		t.Fatalf("reopen: %+v err=%v", b, err)
	}
	if _, _, err := gs.SetBudgetStatus(ctx, "BUD-NOPE", models.BudgetClosed); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("close unknown: %v", err)
	}
	if fresh, err := gs.UpsertBudget(ctx, models.GovBudget{Code: "BUD-NEW"}); err != nil || fresh.Status != models.BudgetOpen {
		t.Fatalf("new line status: %+v err=%v", fresh, err)
	}

	if _, err := gs.UpsertBudget(ctx, models.GovBudget{Code: "BUD-REQ", Approved: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := gs.CreateRequisition(ctx, models.GovRequisition{
		ID: models.NewGovID("GRQ"), No: "REQ-BUD-1", Title: "Cement", BudgetCode: "BUD-REQ",
	}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, gs.DeleteBudget(ctx, "BUD-REQ"), "1 requisition charged to it")

	if _, err := gs.UpsertBudget(ctx, models.GovBudget{Code: "BUD-TYPO", Approved: 100}); err != nil {
		t.Fatal(err)
	}
	if err := gs.DeleteBudget(ctx, "BUD-TYPO"); err != nil {
		t.Fatalf("delete unused budget: %v", err)
	}
	if err := gs.DeleteBudget(ctx, "BUD-TYPO"); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

// A contractor on a contract, or with a platform sign-in, is set inactive.
func TestDeleteContractorOnlyWhileUnused(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	sfx := fmt.Sprint(time.Now().UnixNano())

	onContract, err := gs.CreateContractor(ctx, models.GovContractor{ID: models.NewGovID("GCR"), Name: "Busy Builders " + sfx})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gs.CreateContract(ctx, models.GovContract{
		ID: models.NewGovID("GCT"), Number: "GC-CTR-" + sfx, Name: "Works", Contractor: onContract.Name,
		ContractorID: onContract.ID, Value: 1000, Status: models.GovDraft,
	}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, gs.DeleteContractor(ctx, onContract.ID), "has 1 contract; set its status to inactive")

	withLogin, err := gs.CreateContractor(ctx, models.GovContractor{
		ID: models.NewGovID("GCR"), Name: "Portal Co " + sfx, PlatformUserID: "user-" + sfx,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, gs.DeleteContractor(ctx, withLogin.ID), "has a platform sign-in")

	typo, err := gs.CreateContractor(ctx, models.GovContractor{ID: models.NewGovID("GCR"), Name: "Typo Ltd " + sfx})
	if err != nil {
		t.Fatal(err)
	}
	if err := gs.DeleteContractor(ctx, typo.ID); err != nil {
		t.Fatalf("delete unused contractor: %v", err)
	}
	if err := gs.DeleteContractor(ctx, typo.ID); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}
