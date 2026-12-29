package persistence_test

import (
	"errors"
	"os"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// Migration 035 removes the one test contract, and only while it is exactly
// that record with nothing recorded against it.
func TestMigration035RemovesOnlyTheTestContract(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	sql, err := os.ReadFile("migrations/035_remove_test_contract_menelik.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	const id = "GCT-154BCB2E"
	number := "PRJ-0013"
	left := func(c models.GovContract, record func()) bool {
		t.Helper()
		if _, err := gs.Pool().Exec(ctx, `DELETE FROM gov_requisitions; DELETE FROM gov_contracts`); err != nil {
			t.Fatal(err)
		}
		c.Status = models.GovActive
		if _, err := gs.CreateContract(ctx, c); err != nil {
			t.Fatal(err)
		}
		if record != nil {
			record()
		}
		if _, err := gs.Pool().Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
		_, err := gs.GetContract(ctx, c.ID)
		if err != nil && !errors.Is(err, persistence.ErrGovNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	test := models.GovContract{ID: id, Number: "PRJ-0013", Name: "MENELIK"}
	if left(test, nil) {
		t.Fatal("the test contract is still there")
	}
	other := func(change func(*models.GovContract)) models.GovContract { c := test; change(&c); return c }
	for name, c := range map[string]models.GovContract{
		"another id":     other(func(c *models.GovContract) { c.ID = "GCT-OTHER" }),
		"another number": other(func(c *models.GovContract) { c.Number = "PRJ-0012" }),
		"another name":   other(func(c *models.GovContract) { c.Name = "Menelik Road" }),
		"a value":        other(func(c *models.GovContract) { c.Value = 1 }),
	} {
		if !left(c, nil) {
			t.Errorf("a contract with %s was deleted", name)
		}
	}
	exec := func(q string) func() {
		return func() {
			t.Helper()
			if _, err := gs.Pool().Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, record := range map[string]func(){
		"a milestone": func() {
			if _, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: id, Name: "M", Status: models.MSPending}); err != nil {
				t.Fatal(err)
			}
		},
		"released retention": exec(`INSERT INTO gov_retention_releases (id, contract_id, amount, reason) VALUES ('GRET-T', '` + id + `', 1, 't')`),
		"a request": func() {
			if _, err := gs.CreateRequisition(ctx, models.GovRequisition{ID: models.NewGovID("GRQ"), Title: "Survey", LinkedContract: &number}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		if !left(test, record) {
			t.Errorf("deleted although it has %s", name)
		}
		if _, err := gs.Pool().Exec(ctx, `DELETE FROM gov_retention_releases`); err != nil {
			t.Fatal(err)
		}
	}
}
