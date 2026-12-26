package controllers

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// together sends the same request n times at once and counts the answers.
func together(n int, send func() int) map[int]int {
	var mu sync.Mutex
	var wg sync.WaitGroup
	codes := map[int]int{}
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c := send()
			mu.Lock()
			codes[c]++
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	return codes
}

func onlyOne(t *testing.T, what string, codes map[int]int, ok, n int) {
	t.Helper()
	if codes[ok] != 1 || codes[ok]+codes[http.StatusConflict]+codes[http.StatusUnprocessableEntity]+codes[http.StatusForbidden] != n {
		t.Fatalf("%s: answers %v, want one %d and the rest refused", what, codes, ok)
	}
}

// Eight final approvals at once used to add the variation's amount and days
// once per click.
func TestVariationIsAppliedOnce(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	c, err := gs.CreateContract(ctx, models.GovContract{ID: models.NewGovID("GCT"), Number: "ONCE-1", Name: "Works",
		Contractor: "Acme", Value: 1000, EndDate: "2027-01-01", Status: models.GovActive, Activity: []models.GovActivity{}})
	if err != nil {
		t.Fatal(err)
	}
	v := models.NewVariation(models.NewGovID("GVAR"), c.ID, "V1", "More", 50, 10, "", "", "", models.GovActorFromSession(sessionFor("raiser@iag.test", "Raiser")), "now")
	if _, err := gs.CreateVariation(ctx, v); err != nil {
		t.Fatal(err)
	}
	path := "/v1/governance/variations/" + v.ID + "/advance"
	for i, stage := range []string{"department_head", "procurement", "management"} {
		who := sessionFor(stage+"@iag.test", stage, "variations.update", "contracts.approve_variation_"+stage)
		n := 1
		if i == 2 {
			n = 24 // more than the pool holds: the signer must not wait on a second connection
		}
		onlyOne(t, stage, together(n, func() int { return call(g.AdvanceVariation, "POST", path, `{}`, who).Code }), http.StatusOK, n)
	}
	got, err := gs.GetContract(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Value != 1050 || got.EndDate != "2027-01-11" {
		t.Fatalf("contract is %d to %s, want 1050 to 2027-01-11", got.Value, got.EndDate)
	}
}

func TestPaymentAndConversionHappenOnce(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	c, _ := gs.CreateContract(ctx, models.GovContract{ID: models.NewGovID("GCT"), Number: "ONCE-2", Name: "Works",
		Contractor: "Acme", Value: 1000, Status: models.GovActive, Activity: []models.GovActivity{}})
	m, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "M", Value: 100, Status: "Pending"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := gs.CreatePayment(ctx, models.NewPayment(models.NewGovID("GPAY"), m.ID, c.ID, 100, 0))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := gs.Counts(ctx)
	path := "/v1/governance/payments/" + p.ID + "/advance"
	for i, stage := range []string{"pm_approval", "finance_review", "payment_authorization", "paid"} {
		if i == 3 {
			// Authorized, not yet marked paid: it is still waiting on someone.
			if now, _ := gs.Counts(ctx); now.Payments != before.Payments {
				t.Fatalf("a payment waiting to be marked paid is not counted as open: %d, want %d", now.Payments, before.Payments)
			}
		}
		who := sessionFor(stage+"@iag.test", stage, "payments.update", "contracts.approve_payment_"+stage)
		onlyOne(t, stage, together(8, func() int { return call(g.AdvancePayment, "POST", path, `{}`, who).Code }), http.StatusOK, 8)
	}
	if now, _ := gs.Counts(ctx); now.Payments != before.Payments-1 {
		t.Fatal("a fully signed payment still counts as open")
	}

	rq := models.NewRequisition(models.NewGovID("GREQ"), "ONCE-REQ", "Survey", 10, models.GovActorFromSession(sessionFor("a@iag.test", "A")), "now")
	rq.Status = "Approved"
	if _, err := gs.CreateRequisition(ctx, rq); err != nil {
		t.Fatal(err)
	}
	who := sessionFor("b@iag.test", "B", "requisitions.update")
	onlyOne(t, "convert", together(8, func() int {
		return call(g.ConvertRequisition, "POST", "/v1/governance/requisitions/"+rq.ID+"/convert", `{}`, who).Code
	}), http.StatusCreated, 8)
}

func TestContractNeedsASeparateApprover(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	maker := sessionFor("maker@iag.test", "Maker", "contracts.create", "contracts.update")
	if w := call(g.CreateContract, "POST", "/v1/governance/contracts", `{"name":"X","number":"SEP-0","status":"Active"}`, maker); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("created already Active: %d %s", w.Code, w.Body)
	}
	if w := call(g.CreateContract, "POST", "/v1/governance/contracts", `{"name":"X","number":"SEP-1","value":5}`, maker); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	patch := func(body string, s models.Session) int {
		return call(g.PatchContract, "PATCH", "/v1/governance/contracts/SEP-1", body, s).Code
	}
	mgmt := sessionFor("boss@iag.test", "Boss", "contracts.read", "contracts.approve_requisition_management")
	admin := sessionFor("maker@iag.test", "Renamed")
	admin.Role = "super_admin"
	for _, s := range []struct {
		what, body string
		who        models.Session
		want       int
	}{
		{"management on a draft", `{"status":"Under Review"}`, mgmt, http.StatusForbidden},
		{"maker submits", `{"status":"Under Review"}`, maker, http.StatusOK},
		{"maker approves own", `{"status":"Approved"}`, maker, http.StatusForbidden},
		{"maker as administrator approves own", `{"status":"Approved"}`, admin, http.StatusForbidden},
		{"management edits while approving", `{"status":"Approved","value":9}`, mgmt, http.StatusForbidden},
		{"reader approves", `{"status":"Approved"}`, sessionFor("r@iag.test", "R", "contracts.read"), http.StatusForbidden},
		{"management sends back", `{"status":"Draft"}`, mgmt, http.StatusOK},
		{"maker resubmits", `{"status":"Under Review"}`, maker, http.StatusOK},
		{"management approves", `{"status":"Approved"}`, mgmt, http.StatusOK},
		{"management activates", `{"status":"Active"}`, mgmt, http.StatusForbidden},
		{"maker activates", `{"status":"Active"}`, maker, http.StatusOK},
		{"maker terminates", `{"status":"Terminated"}`, maker, http.StatusOK},
		{"value after the end", `{"value":6}`, maker, http.StatusConflict},
		{"same value restated, documents added", `{"value":5,"documents":[]}`, maker, http.StatusOK},
	} {
		if got := patch(s.body, s.who); got != s.want {
			t.Fatalf("%s: %d, want %d", s.what, got, s.want)
		}
	}
	c, _ := gs.GetContract(ctx, "SEP-1")
	if c.Value != 5 || !strings.EqualFold(c.Activity[0].ByID, "maker@iag.test") {
		t.Fatalf("value %d, creator %+v", c.Value, c.Activity[0])
	}
}
