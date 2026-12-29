package controllers

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// lastPosition is the payment position on the newest contract event queued
// for number.
func lastPosition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, number string) models.PaymentPosition {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT payload FROM contracts.contract_event_outbox
		WHERE event_type=$1 AND payload->'data'->>'number'=$2 ORDER BY id DESC LIMIT 1`, events.TypeGovContractSynced, number).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var e struct {
		Data struct{ PaymentPosition *models.PaymentPosition }
	}
	if err := json.Unmarshal(raw, &e); err != nil || e.Data.PaymentPosition == nil {
		t.Fatalf("no position in %s (%v)", raw, err)
	}
	return *e.Data.PaymentPosition
}

// Every step that moves a contract's money sends where it now stands, and
// sending all contracts again says the same.
func TestPaymentStepsSendThePosition(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	pool := queueAlerts(t, ctx, g)
	maker := sessionFor("maker@iag.test", "Maker", "contracts.create", "contracts.update", "milestones.create", "milestones.update", "milestones.delete", "payments.create", "payments.update", "closeout.update")
	do := func(what string, code int, status int) {
		t.Helper()
		if status != code {
			t.Fatalf("%s = %d, want %d", what, status, code)
		}
	}
	check := func(what string, want models.CurrencyPosition, status string) {
		t.Helper()
		pos := lastPosition(t, ctx, pool, "POS-1")
		if len(pos.Currencies) != 1 || pos.Currencies[0] != want {
			t.Fatalf("%s: %+v, want %+v", what, pos.Currencies, want)
		}
		if got := len(pos.Payments); (status == "") != (got == 0) || got > 1 || (got == 1 && pos.Payments[0].Status != status) {
			t.Fatalf("%s: payments %+v, want %q", what, pos.Payments, status)
		}
	}

	do("contract", 201, call(g.CreateContract, "POST", "/v1/governance/contracts", `{"name":"Works","number":"POS-1","value":5000,"retention":10}`, maker).Code)
	c, err := gs.GetContract(ctx, "POS-1")
	if err != nil {
		t.Fatal(err)
	}
	w := call(g.CreateMilestone, "POST", "/v1/governance/contracts/"+c.ID+"/milestones", `{"name":"Slab","value":1000}`, maker)
	do("milestone", 201, w.Code)
	var m models.GovMilestone
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	pos := models.CurrencyPosition{Currency: "UGX", Value: 5000, Scheduled: 1000}
	check("milestone added", pos, "")

	do("payment", 201, call(g.CreatePayment, "POST", "/v1/governance/milestones/"+m.ID+"/payment", `{}`, maker).Code)
	pos.InApproval = 900
	check("raised", pos, models.PaymentInApproval)
	p, err := gs.GetPaymentByMilestone(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	do("correction", 200, call(g.PatchPayment, "PATCH", "/v1/governance/payments/"+p.ID, `{"amount":800}`, maker).Code)
	pos.InApproval = 720
	check("corrected", pos, models.PaymentInApproval)

	sign := func(stage string) {
		t.Helper()
		do(stage, 200, call(g.AdvancePayment, "POST", "/v1/governance/payments/"+p.ID+"/advance", `{}`,
			sessionFor(stage+"@iag.test", stage, "payments.update", "contracts.approve_payment_"+stage)).Code)
	}
	sign("pm_approval")
	sign("finance_review")
	check("in review", pos, models.PaymentInApproval)
	sign("payment_authorization")
	pos.InApproval, pos.Authorized, pos.RetentionHeld = 0, 720, 80
	check("authorized", pos, models.PaymentAuthorized)
	sign("paid")
	pos.Paid = 720
	check("paid", pos, models.PaymentPaid)
	do("release", 200, call(g.ReleaseRetention, "POST", "/v1/governance/contracts/"+c.ID+"/retention/release", `{"amount":30,"reason":"defects done"}`, maker).Code)
	pos.RetentionHeld, pos.RetentionReleased = 50, 30
	check("retention released", pos, models.PaymentPaid)

	do("send all again", 200, call(g.RepublishContracts, "POST", "/v1/governance/contracts/republish", ``, maker).Code)
	check("sent again", pos, models.PaymentPaid)

	w = call(g.CreateMilestone, "POST", "/v1/governance/contracts/"+c.ID+"/milestones", `{"name":"Roof","value":400}`, maker)
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	do("reprice", 200, call(g.PatchMilestone, "PATCH", "/v1/governance/milestones/"+m.ID, `{"value":500}`, maker).Code)
	pos.Scheduled = 1500
	check("milestone repriced", pos, models.PaymentPaid)
	do("delete", 204, call(g.DeleteMilestone, "DELETE", "/v1/governance/milestones/"+m.ID, ``, maker).Code)
	pos.Scheduled = 1000
	check("milestone deleted", pos, models.PaymentPaid)
}
