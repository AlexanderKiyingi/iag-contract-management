package persistence_test

import (
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// A challenge can name its contract; listing by contract returns only that
// contract's challenges, and an update can move or clear the link.
func TestChallengesByContract(t *testing.T) {
	gs, ctx, done := govTestStore(t)
	defer done()
	if _, err := gs.Pool().Exec(ctx, "TRUNCATE TABLE gov_challenges"); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	c, err := gs.CreateContract(ctx, models.GovContract{ID: "GCT-CH1", Number: "CH-1", Name: "Road works", Value: 1, Currency: "UGX", ExchangeRate: 1, Status: models.GovDraft})
	if err != nil {
		t.Fatalf("create contract: %v", err)
	}
	linked, err := gs.CreateChallenge(ctx, models.Challenge{ID: "GCHL-T1", ContractID: c.ID, Period: "2026-12", Category: "Material Supply", Description: "Sand late", Priority: "High"})
	if err != nil || linked.ContractID != c.ID || linked.Seq != 1 {
		t.Fatalf("create linked: %+v %v", linked, err)
	}
	if _, err := gs.CreateChallenge(ctx, models.Challenge{ID: "GCHL-T2", Period: "2026-12", Category: "Weather", Description: "Rain", Priority: "Medium"}); err != nil {
		t.Fatalf("create report-wide: %v", err)
	}

	got, err := gs.ListChallenges(ctx, "", c.ID)
	if err != nil || len(got) != 1 || got[0].ID != "GCHL-T1" {
		t.Fatalf("by contract: %+v %v", got, err)
	}
	all, err := gs.ListChallenges(ctx, "2026-12", "")
	if err != nil || len(all) != 2 {
		t.Fatalf("by period: %+v %v", all, err)
	}

	linked.ContractID = ""
	if _, err := gs.UpdateChallenge(ctx, *linked); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if got, _ := gs.ListChallenges(ctx, "", c.ID); len(got) != 0 {
		t.Fatalf("after unlink: %+v", got)
	}
}
