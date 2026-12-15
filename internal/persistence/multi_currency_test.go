package persistence_test

import (
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// A contract in UGX that gains USD through a variation: the variation, its
// milestone and payment keep their own currency and rate, and the USD amount
// lands in other_values while `value` stays the UGX figure.
func TestMultiCurrencyContract(t *testing.T) {
	gs, ctx, done := govTestStore(t)
	defer done()

	c, err := gs.CreateContract(ctx, models.GovContract{ID: "GCT-MC1", Number: "MC-1", Name: "Multi-currency",
		Value: 1_000_000, Currency: "UGX", ExchangeRate: 1, Status: models.GovActive})
	if err != nil {
		t.Fatalf("create contract: %v", err)
	}
	if c.ExchangeRate != 1 || len(c.OtherValues) != 0 {
		t.Fatalf("new contract: rate %v others %v", c.ExchangeRate, c.OtherValues)
	}

	v := models.NewVariation("GVAR-MC1", c.ID, "VO-01", "Imported pumps", 40_000, 0, "", "", "", models.GovActor{ID: "pm@iag.local", DisplayName: "PM"}, "15 Dec 2026")
	v.Currency, v.ExchangeRate = "USD", 3712.5
	if _, err := gs.CreateVariation(ctx, v); err != nil {
		t.Fatalf("create variation: %v", err)
	}
	got, err := gs.GetVariation(ctx, v.ID)
	if err != nil || got.Currency != "USD" || got.ExchangeRate != 3712.5 {
		t.Fatalf("variation round-trip: %+v %v", got, err)
	}

	if err := gs.AddContractOtherValue(ctx, c.ID, "USD", 40_000); err != nil {
		t.Fatalf("add other value: %v", err)
	}
	if err := gs.AddContractOtherValue(ctx, c.ID, "USD", 2_500); err != nil {
		t.Fatalf("add other value again: %v", err)
	}
	c2, err := gs.GetContract(ctx, c.ID)
	if err != nil {
		t.Fatalf("get contract: %v", err)
	}
	if c2.Value != 1_000_000 || c2.OtherValues["USD"] != 42_500 {
		t.Fatalf("values: UGX %d, others %v", c2.Value, c2.OtherValues)
	}

	// Saving the contract (any edit) must not drop the other currencies.
	c2.Name = "Multi-currency (renamed)"
	c2.ExchangeRate = 1
	c3, err := gs.UpdateContract(ctx, *c2)
	if err != nil || c3.OtherValues["USD"] != 42_500 {
		t.Fatalf("update kept others? %v %v", c3, err)
	}

	m, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: "GMS-MC1", ContractID: c.ID, Name: "Pumps delivered",
		Value: 20_000, Currency: "USD", Status: models.MSPending})
	if err != nil || m.Currency != "USD" {
		t.Fatalf("milestone: %+v %v", m, err)
	}
	p := models.NewPayment("GPAY-MC1", m.ID, c.ID, 20_000, 0)
	p.Currency = "USD"
	pp, err := gs.CreatePayment(ctx, p)
	if err != nil || pp.Currency != "USD" {
		t.Fatalf("payment: %+v %v", pp, err)
	}
}
