package persistence_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// APPROVAL_CHAINS_FROM_DB: governance chains served from the platform chain
// store. Requires TEST_DATABASE_URL.

func resetChainStoreRows(t *testing.T, gs *persistence.GovStore) {
	t.Helper()
	for _, tbl := range []string{"approval_chain_changes", "approval_chain_desks", "approval_chains"} {
		// The tables may not exist yet on a fresh database.
		_, _ = gs.Pool().Exec(t.Context(), "DELETE FROM "+tbl+" WHERE service = $1", persistence.ChainStoreService)
	}
}

func TestChainStore_SeedsFromTodaysChainsAndPinsRecords(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer models.ResetGovernanceChains()
	resetChainStoreRows(t, gs)
	defer resetChainStoreRows(t, gs)

	// A payment raised before the switch went on: unpinned, in flight.
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := gs.CreateContract(ctx, models.GovContract{ID: models.NewGovID("GCT"), Number: "GC-CS-1", Name: "Chain store",
		Contractor: "Acme", Value: 1, Status: models.GovDraft, Activity: []models.GovActivity{}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "M", Value: 1000, Status: models.MSPending})
	if err != nil {
		t.Fatal(err)
	}
	early := models.NewPayment(models.NewGovID("GPAY"), m.ID, c.ID, 1000, 0)
	if early.ChainKey != "" {
		t.Fatalf("switch off: payment carries a chain key %q", early.ChainKey)
	}
	if _, err := gs.CreatePayment(ctx, early); err != nil {
		t.Fatal(err)
	}

	if err := gs.UseChainStore(ctx); err != nil {
		t.Fatal(err)
	}
	st := gs.ChainStore()

	// Seeded as version 1 from today's chains: same desks, permissions and
	// role patterns; every chain moves money; the authorization desk is required.
	for _, want := range models.DefaultGovernanceChains() {
		got, err := st.ActiveOne(ctx, want.ChainKey)
		if err != nil {
			t.Fatal(err)
		}
		if got.Version != 1 || !got.MovesMoney || got.TerminalLabel != want.TerminalLabel ||
			got.NoSuccessiveApprover != want.NoSuccessiveApprover {
			t.Fatalf("%s seeded as %+v", want.ChainKey, got)
		}
		var keys, perms []string
		for _, d := range got.Desks {
			keys = append(keys, d.Key)
		}
		for _, d := range want.Desks {
			perms = append(perms, d.RequiredPerm)
		}
		if !reflect.DeepEqual(keys, want.DeskKeys()) {
			t.Fatalf("%s desks %v, want %v", want.ChainKey, keys, want.DeskKeys())
		}
		live, _ := models.GovernanceChain(want.ChainKey)
		if !reflect.DeepEqual(live, want) {
			t.Fatalf("%s live chain differs from today's:\n got %+v\nwant %+v", want.ChainKey, live, want)
		}
		for i, d := range got.Desks {
			if d.RequiredPerm != perms[i] || !reflect.DeepEqual(d.RolePatterns, []string{models.AnyRolePattern}) {
				t.Fatalf("%s desk %s seeded as %+v", want.ChainKey, d.Key, d)
			}
		}
	}
	views, _ := st.Chains(ctx)
	for _, v := range views {
		if v.Key == models.ChainGovPayment && !reflect.DeepEqual(v.RequiredDesks, []string{models.PaymentAuthorizationDesk}) {
			t.Fatalf("required desks = %v", v.RequiredDesks)
		}
	}

	// The unpinned payment in flight was pinned to the version it is walking.
	got, err := gs.GetPayment(ctx, early.ID)
	if err != nil || got.ChainKey != "gov.payment@1" {
		t.Fatalf("early payment pin = %q, %v", got.ChainKey, err)
	}

	// A payment raised now is pinned to version 1, and says so when read back.
	p1 := models.NewPayment(models.NewGovID("GPAY"), m.ID+"x", c.ID, 1000, 0)
	if p1.ChainKey != "gov.payment@1" {
		t.Fatalf("new payment pinned to %q", p1.ChainKey)
	}
	p1.MilestoneID = m.ID
	// (The milestone already has `early`; use a second milestone.)
	m2, _ := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "M2", Value: 1000, Status: models.MSPending})
	p1.MilestoneID = m2.ID
	created, err := gs.CreatePayment(ctx, p1)
	if err != nil || created.ChainKey != "gov.payment@1" {
		t.Fatalf("created %+v %v", created, err)
	}

	// Draft v2 without the Finance Review desk; a draft that drops the
	// authorization desk is refused outright.
	v1, _ := st.ActiveOne(ctx, models.ChainGovPayment)
	noAuth := v1
	noAuth.Desks = nil
	for _, d := range v1.Desks {
		if d.Key != models.PaymentAuthorizationDesk {
			noAuth.Desks = append(noAuth.Desks, d)
		}
	}
	if _, err := st.Draft(ctx, models.ChainGovPayment, noAuth, "alice@iag", "drop auth"); !errors.Is(err, chainstore.ErrInvalid) {
		t.Fatalf("dropping the authorization desk: %v", err)
	}
	v2 := v1
	v2.Desks = nil
	for _, d := range v1.Desks {
		if d.Key != "Finance Review" {
			v2.Desks = append(v2.Desks, d)
		}
	}
	if _, err := st.Draft(ctx, models.ChainGovPayment, v2, "alice@iag", "no finance review"); err != nil {
		t.Fatal(err)
	}
	// Second person: not the drafter, and only with the permission.
	if _, err := st.Confirm(ctx, models.ChainGovPayment, "alice@iag", "", true); !errors.Is(err, chainstore.ErrSameConfirmer) {
		t.Fatalf("self-confirm: %v", err)
	}
	if _, err := st.Confirm(ctx, models.ChainGovPayment, "bob@iag", "", false); !errors.Is(err, chainstore.ErrMayNotConfirm) {
		t.Fatalf("confirm without the permission: %v", err)
	}
	if _, err := st.Confirm(ctx, models.ChainGovPayment, "bob@iag", "", true); err != nil {
		t.Fatal(err)
	}
	gs.RefreshChains(ctx)

	// A new payment takes the new chain: three desks, authorization second.
	m3, _ := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "M3", Value: 1000, Status: models.MSPending})
	p2 := models.NewPayment(models.NewGovID("GPAY"), m3.ID, c.ID, 1000, 0)
	if p2.ChainKey != "gov.payment@2" || len(p2.History) != 3 {
		t.Fatalf("new payment: %q %d desks", p2.ChainKey, len(p2.History))
	}
	if _, err := gs.CreatePayment(ctx, p2); err != nil {
		t.Fatal(err)
	}

	// Walk both. The old payment keeps its four desks and authorizes on the
	// third; the new one authorizes on its second desk and is paid on its third.
	walk := func(id string, want int, authAt int) {
		t.Helper()
		var authorizedAt int
		var paidAt int
		for i := 1; i <= want; i++ {
			p, err := gs.GetPayment(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			_, authorized, paid, aerr := p.Advance(testApprover(fmt.Sprintf("%s-approver-%d", id, i)), "now")
			if aerr != nil {
				t.Fatalf("%s advance %d: %v", id, i, aerr)
			}
			if _, err := gs.UpdatePayment(ctx, *p, p.Stage-1); err != nil {
				t.Fatal(err)
			}
			if authorized {
				authorizedAt = i
			}
			if paid {
				paidAt = i
			}
		}
		if authorizedAt != authAt || paidAt != want {
			t.Fatalf("%s: authorized at %d (want %d), paid at %d (want %d)", id, authorizedAt, authAt, paidAt, want)
		}
	}
	walk(created.ID, 4, 3)
	walk(p2.ID, 3, 2)
	// The payment raised before any chain was stored was pinned to v1 as well.
	walk(early.ID, 4, 3)

	// Record read-back keeps the pin through updates.
	done, _ := gs.GetPayment(ctx, created.ID)
	if done.ChainKey != "gov.payment@1" || done.Status != "Paid" {
		t.Fatalf("after walking: %q %q", done.ChainKey, done.Status)
	}
}

func TestChainStore_VariationAndRequisitionPinSurviveEdits(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer models.ResetGovernanceChains()
	resetChainStoreRows(t, gs)
	defer resetChainStoreRows(t, gs)
	if err := gs.UseChainStore(ctx); err != nil {
		t.Fatal(err)
	}
	st := gs.ChainStore()

	rq := models.NewRequisition(models.NewGovID("GREQ"), "REQ-CS-1", "Pinned", 1, testApprover("pm"), "now")
	if rq.ChainKey != "gov.requisition@1" {
		t.Fatalf("pin = %q", rq.ChainKey)
	}
	if _, err := gs.CreateRequisition(ctx, rq); err != nil {
		t.Fatal(err)
	}

	// Rename a desk: a structural change that the stored-matrix API refuses while
	// anything is in flight. Here it is just a new version.
	cur, _ := st.ActiveOne(ctx, models.ChainGovRequisition)
	next := cur
	next.Desks = append([]chainstore.DeskDef(nil), cur.Desks...)
	next.Desks[2].Key = "Finance Office"
	next.Desks[2].RequiredPerm = models.StagePermission(models.ChainGovRequisition, "Finance")
	if _, err := st.Draft(ctx, models.ChainGovRequisition, next, "alice@iag", "rename"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Confirm(ctx, models.ChainGovRequisition, "bob@iag", "", true); err != nil {
		t.Fatal(err)
	}
	gs.RefreshChains(ctx)

	stored, err := gs.GetRequisition(ctx, rq.ID)
	if err != nil || stored.ChainKey != "gov.requisition@1" {
		t.Fatalf("stored pin = %q, %v", stored.ChainKey, err)
	}
	for i := 1; i <= 3; i++ {
		approved, err := stored.Advance(testApprover(fmt.Sprintf("a%d", i)), "now")
		if err != nil {
			t.Fatalf("advance %d: %v", i, err)
		}
		if approved != (i == 3) {
			t.Fatalf("approved at %d = %v", i, approved)
		}
	}
	if stored.Approvals[2].Step != "Finance" {
		t.Fatalf("old requisition walked %q, want its own desk Finance", stored.Approvals[2].Step)
	}
	fresh := models.NewRequisition(models.NewGovID("GREQ"), "REQ-CS-2", "New", 1, testApprover("pm"), "now")
	if fresh.ChainKey != "gov.requisition@2" || fresh.Approvals[2].Step != "Finance Office" {
		t.Fatalf("fresh requisition %q %v", fresh.ChainKey, fresh.Approvals)
	}

	// A pin this instance cannot load is refused, not walked on another chain.
	bad := *stored
	bad.Status, bad.Stage, bad.ChainKey = "Pending Approval", 1, "gov.requisition@99"
	if _, err := bad.Advance(testApprover("z"), "now"); !errors.Is(err, models.ErrChainVersionUnavailable) {
		t.Fatalf("unknown version: %v", err)
	}
}

func TestChainStore_SwitchOffLeavesRecordsAsTheyWere(t *testing.T) {
	gs, ctx, cleanup := govTestStore(t)
	defer cleanup()
	defer models.ResetGovernanceChains()
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatal(err)
	}
	if gs.ChainStore() != nil {
		t.Fatal("chain store on by default")
	}
	rq := models.NewRequisition(models.NewGovID("GREQ"), "REQ-OFF-1", "Off", 1, testApprover("pm"), "now")
	if rq.ChainKey != "" {
		t.Fatalf("pin with the switch off: %q", rq.ChainKey)
	}
	created, err := gs.CreateRequisition(ctx, rq)
	if err != nil || created.ChainKey != "" {
		t.Fatalf("created %+v %v", created, err)
	}
	// Refreshing is a no-op.
	gs.RefreshChains(ctx)
}
