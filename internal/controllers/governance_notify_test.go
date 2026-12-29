package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

type sentAlert struct {
	Audience, Recipient, TemplateID string
	Variables                       map[string]string
}

// alertsAfter runs do and returns the alerts it queued, in order.
func alertsAfter(t *testing.T, ctx context.Context, pool *pgxpool.Pool, do func()) []sentAlert {
	t.Helper()
	var from int64
	if err := pool.QueryRow(ctx, `SELECT COALESCE(MAX(id),0) FROM contracts.contract_event_outbox`).Scan(&from); err != nil {
		t.Fatal(err)
	}
	do()
	rows, err := pool.Query(ctx, `SELECT payload FROM contracts.contract_event_outbox WHERE id>$1 AND event_type=$2 ORDER BY id`, from, events.TypeAlertRaised)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []sentAlert
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var e struct{ Data sentAlert }
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e.Data)
	}
	return out
}

// queueAlerts gives g an event bus whose events are queued in the database and
// never sent: no publisher runs here.
func queueAlerts(t *testing.T, ctx context.Context, g *GovernanceController) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "contracts, public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	bus := events.New(events.Config{Brokers: []string{"127.0.0.1:1"}, Enabled: true})
	bus.UseOutbox(outbox.NewStore(pool))
	g.events = bus
	return pool
}

func TestEveryStepTellsWhoeverIsNext(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	pool := queueAlerts(t, ctx, g)

	want := func(what string, got []sentAlert, audience, template string, words ...string) {
		t.Helper()
		if len(got) != 1 || got[0].Audience != audience || got[0].TemplateID != template {
			t.Fatalf("%s: %+v, want one %s to %s", what, got, template, audience)
		}
		text := got[0].Variables["Title"] + " | " + got[0].Variables["Body"]
		for _, w := range words {
			if !strings.Contains(text, w) {
				t.Fatalf("%s: %q does not say %q", what, text, w)
			}
		}
	}

	maker := sessionFor("maker@iag.test", "Maker", "contracts.create", "contracts.update", "payments.create", "variations.create", "requisitions.create")
	got := alertsAfter(t, ctx, pool, func() {
		call(g.CreateContract, "POST", "/v1/governance/contracts", `{"name":"Works","number":"NTF-1","value":5000,"status":"Under Review"}`, maker)
	})
	want("contract submitted", got, "approvals.contracts.contract_approval", "approval.pending", "NTF-1", "UGX 5,000")

	c, err := gs.GetContract(ctx, "NTF-1")
	if err != nil {
		t.Fatal(err)
	}
	m, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "Certificate 1", Value: 1250000, Currency: "USD", Status: "Pending"})
	if err != nil {
		t.Fatal(err)
	}
	raise := func() { call(g.CreatePayment, "POST", "/v1/governance/milestones/"+m.ID+"/payment", `{}`, maker) }
	want("payment raised", alertsAfter(t, ctx, pool, raise), "approvals.contracts.payment_pm_approval", "approval.pending", "Certificate 1", "NTF-1", "USD 1,250,000", "PM Approval")
	if again := alertsAfter(t, ctx, pool, raise); len(again) != 0 {
		t.Fatalf("raising the same payment again sent %+v", again)
	}
	p, err := gs.GetPaymentByMilestone(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(stage string) []sentAlert {
		return alertsAfter(t, ctx, pool, func() {
			call(g.AdvancePayment, "POST", "/v1/governance/payments/"+p.ID+"/advance", `{}`,
				sessionFor(stage+"@iag.test", stage, "payments.update", "contracts.approve_payment_"+stage))
		})
	}
	want("PM signed", sign("pm_approval"), "approvals.contracts.payment_finance_review", "approval.pending", "Finance Review")
	want("Finance signed", sign("finance_review"), "approvals.contracts.payment_payment_authorization", "approval.pending", "Payment Authorization")
	want("authorised", sign("payment_authorization"), "approvals.contracts.payment_paid", "approval.pending", "waiting to be marked as paid")
	want("paid", sign("paid"), models.ApprovalsAudience, "approval.decision", "marked as paid")

	got = alertsAfter(t, ctx, pool, func() {
		call(g.CreateVariation, "POST", "/v1/governance/contracts/"+c.ID+"/variations", `{"title":"More","number":"V1","amount":-1500}`, maker)
	})
	want("variation raised", got, "approvals.contracts.variation_department_head", "approval.pending", "V1", "UGX -1,500", "Department Head")
	got = alertsAfter(t, ctx, pool, func() {
		call(g.CreateRequisition, "POST", "/v1/governance/requisitions", `{"title":"Survey","estimate":900}`, maker)
	})
	want("request raised", got, "approvals.contracts.requisition_department_head", "approval.pending", "Survey", "UGX 900")
}

// The contract's manager is told about their own contract, and what is raised
// on it, in person as well as the desk; and whoever they replaced is not.
func TestTheContractManagerIsTold(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	pool := queueAlerts(t, ctx, g)
	maker := sessionFor("maker@iag.test", "Maker", "contracts.create", "contracts.update", "payments.create", "variations.create", "requisitions.create")
	boss := sessionFor("boss@iag.test", "Boss", "contracts.update", "variations.update", "contracts.approve_variation_department_head")

	// told is who heard, desk first: "audience|address template".
	told := func(what string, do func(), want ...string) []sentAlert {
		t.Helper()
		sent := alertsAfter(t, ctx, pool, do)
		var got []string
		for _, a := range sent {
			got = append(got, a.Audience+"|"+a.Recipient+" "+a.TemplateID)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s told %v, want %v", what, got, want)
		}
		return sent
	}
	do := func(h http.HandlerFunc, method, path, body string, who models.Session, code int) func() {
		return func() {
			t.Helper()
			if w := call(h, method, path, body, who); w.Code != code {
				t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
			}
		}
	}

	told("a draft", do(g.CreateContract, "POST", "/v1/governance/contracts",
		`{"name":"Works","number":"MGR-1","value":5000,"pm":"Ann Akello","managerEmployeeNo":"E-1","managerEmail":" ann@iag.test "}`, maker, 201))
	c, err := gs.GetContract(ctx, "MGR-1")
	if err != nil || c.PM != "Ann Akello" || c.ManagerEmployeeNo != "E-1" || c.ManagerEmail != "ann@iag.test" {
		t.Fatalf("saved %+v, %v", c, err)
	}
	path := "/v1/governance/contracts/" + c.ID
	told("submitted", do(g.PatchContract, "PATCH", path, `{"status":"Under Review"}`, maker, 200),
		"approvals.contracts.contract_approval| approval.pending", "|ann@iag.test approval.pending")
	told("sent back", do(g.PatchContract, "PATCH", path, `{"status":"Draft"}`, boss, 200),
		"approvals.contracts| approval.decision", "|ann@iag.test approval.decision")
	told("resubmitted", do(g.PatchContract, "PATCH", path, `{"status":"Under Review"}`, maker, 200),
		"approvals.contracts.contract_approval| approval.pending", "|ann@iag.test approval.pending")
	told("approved", do(g.PatchContract, "PATCH", path, `{"status":"Approved"}`, boss, 200),
		"approvals.contracts| approval.decision", "|ann@iag.test approval.decision")

	sent := told("variation raised", do(g.CreateVariation, "POST", path+"/variations", `{"title":"More","number":"V1","amount":100}`, maker, 201),
		"approvals.contracts.variation_department_head| approval.pending", "|ann@iag.test approval.pending")
	if title := sent[1].Variables["Title"]; strings.Contains(title, "needs you") || !strings.Contains(title, "V1") {
		t.Fatalf("the manager is asked to sign: %q", title)
	}
	vs, err := gs.ListVariations(ctx, c.ID)
	if err != nil || len(vs) != 1 {
		t.Fatalf("variations %v, %v", vs, err)
	}
	told("variation rejected", do(g.RejectVariation, "POST", "/v1/governance/variations/"+vs[0].ID+"/reject", `{"reason":"no"}`, boss, 200),
		"approvals.contracts| approval.decision", "|ann@iag.test approval.decision")

	m, err := gs.CreateMilestone(ctx, models.GovMilestone{ID: models.NewGovID("GMS"), ContractID: c.ID, Name: "Cert", Value: 10, Status: "Pending"})
	if err != nil {
		t.Fatal(err)
	}
	told("payment raised", do(g.CreatePayment, "POST", "/v1/governance/milestones/"+m.ID+"/payment", `{}`, maker, 201),
		"approvals.contracts.payment_pm_approval| approval.pending", "|ann@iag.test approval.pending")
	// A request has no contract yet, so no manager.
	told("request raised", do(g.CreateRequisition, "POST", "/v1/governance/requisitions", `{"title":"Survey","estimate":900}`, maker, 201),
		"approvals.contracts.requisition_department_head| approval.pending")

	// Saving the same name keeps the person; an app that only knows the name
	// and changes it must not leave notices going to the last manager.
	do(g.PatchContract, "PATCH", path, `{"pm":"Ann Akello","location":"Gulu"}`, maker, 200)()
	if c, _ = gs.GetContract(ctx, c.ID); c.ManagerEmail != "ann@iag.test" {
		t.Fatalf("saving the same name lost the address: %+v", c)
	}
	do(g.PatchContract, "PATCH", path, `{"pm":"Ben Okot"}`, maker, 200)()
	if c, _ = gs.GetContract(ctx, c.ID); c.ManagerEmail != "" || c.ManagerEmployeeNo != "" {
		t.Fatalf("the previous manager is still addressed: %+v", c)
	}
	told("variation with no address", do(g.CreateVariation, "POST", path+"/variations", `{"title":"Again","number":"V2","amount":1}`, maker, 201),
		"approvals.contracts.variation_department_head| approval.pending")
	do(g.PatchContract, "PATCH", path, `{"managerEmail":"Ben <ben@iag.test>"}`, maker, 400)()
	do(g.PatchContract, "PATCH", path, `{"managerEmail":"ben@iag.test, x@iag.test"}`, maker, 400)()
}

func TestAContractorDoesNotSeeTheManagersAddress(t *testing.T) {
	c := forContractor(models.GovContract{PM: "Ann", ManagerEmployeeNo: "E-1", ManagerEmail: "ann@iag.test"})
	if c.PM != "Ann" || c.ManagerEmail != "" || c.ManagerEmployeeNo != "" {
		t.Fatalf("%+v", c)
	}
}
