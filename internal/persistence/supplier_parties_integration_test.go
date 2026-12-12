package persistence_test

import (
	"context"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// Migration 027: contractors keep a supplier party id, and the supplier mirror
// upserts without blanking known fields. Requires TEST_DATABASE_URL.
func TestIntegration_ContractorSupplierParty(t *testing.T) {
	pg, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gov := persistence.NewGovStore(pg.Pool)
	party := "6f1c1b7e-0000-4000-8000-0000000000aa"

	if err := gov.UpsertSupplierParty(ctx, models.SupplierParty{PartyID: party, Code: "V-9", Name: "Builder Ltd", Email: "a@b.c"}); err != nil {
		t.Fatal(err)
	}
	if err := gov.UpsertSupplierParty(ctx, models.SupplierParty{PartyID: party, Name: "Builder Limited"}); err != nil {
		t.Fatal(err)
	}
	list, err := gov.ListSupplierParties(ctx, "builder")
	if err != nil || len(list) != 1 || list[0].Name != "Builder Limited" || list[0].Email != "a@b.c" || list[0].Code != "V-9" {
		t.Fatalf("suppliers = %+v, %v", list, err)
	}

	c, err := gov.CreateContractor(ctx, models.GovContractor{ID: models.NewGovID("CON"), Name: "Builder (test)", PartyID: party})
	if err != nil || c.PartyID != party {
		t.Fatalf("create = %+v, %v", c, err)
	}
	c.PartyID = ""
	c, err = gov.UpdateContractor(ctx, *c)
	if err != nil || c.PartyID != "" {
		t.Fatalf("unlink = %+v, %v", c, err)
	}
	_ = gov.DeleteContractor(ctx, c.ID)
}
