package persistence_test

import (
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// An action item can move to another period. It takes the next number there, as
// (period, seq) is unique; an edit within its period keeps its number.
func TestActionItemMovesPeriod(t *testing.T) {
	gs, ctx, done := govTestStore(t)
	defer done()
	if _, err := gs.Pool().Exec(ctx, "TRUNCATE TABLE gov_action_items"); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	add := func(id, period string) *models.ActionItem {
		a, err := gs.CreateActionItem(ctx, models.ActionItem{ID: id, Period: period, Priority: "High", Text: id, Party: "A", Status: "Open"})
		if err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
		return a
	}
	add("GACT-T1", "2026-11")
	moving := add("GACT-T2", "2026-12") // seq 1, taken in November too

	moving.Party = "B"
	same, err := gs.UpdateActionItem(ctx, *moving)
	if err != nil || same.Seq != 1 || same.Party != "B" || same.Period != "2026-12" {
		t.Fatalf("edit in place: %+v %v", same, err)
	}
	moving.Period = "2026-11"
	got, err := gs.UpdateActionItem(ctx, *moving)
	if err != nil || got.Period != "2026-11" || got.Seq != 2 {
		t.Fatalf("move: %+v %v", got, err)
	}
}
