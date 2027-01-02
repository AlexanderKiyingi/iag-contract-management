package persistence_test

import (
	"errors"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

func requestStore(t *testing.T) (*persistence.GovStore, func(), func(cat, subject string) *models.GovRequest) {
	t.Helper()
	gs, ctx, cleanup := govTestStore(t)
	if _, err := gs.Pool().Exec(ctx, "TRUNCATE TABLE gov_request_steps, gov_general_requests RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	actor := models.GovActor{ID: "alice@iag.test", Email: "alice@iag.test", DisplayName: "Alice"}
	raise := func(cat, subject string) *models.GovRequest {
		t.Helper()
		amt := 100.0
		r, err := gs.CreateRequest(ctx, func(ref string) (models.GovRequest, error) {
			return models.NewGovRequest(ref, "", models.GovRequestInput{Category: &cat, Subject: &subject, Amount: &amt}, actor, time.Now().UTC())
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	return gs, cleanup, raise
}

func TestRequests_CreateListAndOptimisticSave(t *testing.T) {
	gs, cleanup, raise := requestStore(t)
	defer cleanup()
	ctx := t.Context()

	a := raise("General", "Cement")
	b := raise("Equipment / vehicle", "Pickup hire")
	if a.Reference != "GREQ-0001" || b.Reference != "GREQ-0002" {
		t.Fatalf("references %s %s", a.Reference, b.Reference)
	}
	// Another service's categories are never listed.
	if _, err := gs.Pool().Exec(ctx, `INSERT INTO gov_general_requests (id, reference, subject, category, status)
		VALUES ('22222222-2222-2222-2222-222222222222','REQ-FUEL','Fuel','Fuel','Submitted')`); err != nil {
		t.Fatal(err)
	}
	items, total, err := gs.ListRequests(ctx, persistence.RequestFilter{PageSize: 1})
	if err != nil || total != 2 || len(items) != 1 {
		t.Fatalf("list: %d %d %v", total, len(items), err)
	}
	if items, total, _ = gs.ListRequests(ctx, persistence.RequestFilter{Category: "Equipment / vehicle"}); total != 1 || items[0].Reference != b.Reference {
		t.Fatalf("by category: %d", total)
	}
	if _, total, _ = gs.ListRequests(ctx, persistence.RequestFilter{Search: "cem"}); total != 1 {
		t.Fatalf("search: %d", total)
	}
	if _, total, _ = gs.ListRequests(ctx, persistence.RequestFilter{Statuses: []string{"Submitted"}}); total != 0 {
		t.Fatalf("statuses (fuel is not ours): %d", total)
	}

	// Two writers: the second to save a stale status is refused.
	flow := models.RequestFlow{}
	_ = flow
	first, _ := gs.GetRequest(ctx, a.Reference, false)
	second, _ := gs.GetRequest(ctx, a.Reference, false)
	first.Status = "Submitted"
	if err := gs.SaveRequest(ctx, *first, "Draft", &models.RequestStep{Action: "submit", By: "Alice", FromStatus: "Draft", ToStatus: "Submitted", Standing: true, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	second.Status = "Cancelled"
	if err := gs.SaveRequest(ctx, *second, "Draft", nil); !errors.Is(err, persistence.ErrGovStale) {
		t.Fatalf("stale save: %v", err)
	}
	got, _ := gs.GetRequest(ctx, a.Reference, false)
	steps, err := gs.RequestSteps(ctx, got.ID)
	if err != nil || got.Status != "Submitted" || got.PlatformEditedAt == nil || len(steps) != 2 || steps[0].Action != "create" || steps[1].Action != "submit" {
		t.Fatalf("after save: %+v %v %v", got, steps, err)
	}
	if _, err := gs.GetRequest(ctx, "GREQ-9999", false); !errors.Is(err, persistence.ErrGovNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestRequests_ChainsAreSeededFromTheMonolith(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer models.ResetGovernanceChains()
	resetChainStoreRows(t, gs)
	defer resetChainStoreRows(t, gs)
	if err := gs.UseChainStore(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range models.RequestChainKeys {
		d, err := gs.ChainStore().ActiveOne(ctx, key)
		if err != nil || d.Version != 1 || len(d.Desks) != 5 || !d.MovesMoney {
			t.Fatalf("%s: %+v %v", key, d, err)
		}
		skip, err := gs.ChainStore().Skippable(ctx, key)
		if err != nil || len(skip) != 3 {
			t.Fatalf("%s skippable %v %v", key, skip, err)
		}
		f, err := gs.RequestFlowFor(ctx, &models.GovRequest{ChainKey: key + "@1"})
		if err != nil || f.Chain == nil || !f.Skippable["cfo"] || f.Skippable["ceo"] {
			t.Fatalf("flow %s: %+v %v", key, f, err)
		}
	}
	pin, err := gs.PinRequestChain(ctx, models.ChainRequestEquipment)
	if err != nil || pin != "request.equipment@1" {
		t.Fatalf("pin %q %v", pin, err)
	}
}
