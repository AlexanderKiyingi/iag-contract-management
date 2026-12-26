package controllers

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

type sentAlert struct {
	Audience, TemplateID string
	Variables            map[string]string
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

func TestEveryStepTellsWhoeverIsNext(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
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
	// Events are queued in the database and never sent: no publisher runs here.
	bus := events.New(events.Config{Brokers: []string{"127.0.0.1:1"}, Enabled: true})
	bus.UseOutbox(outbox.NewStore(pool))
	g.events = bus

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
