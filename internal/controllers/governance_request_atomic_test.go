package controllers

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

// A request's last approval and its message to procurement are saved together,
// and so are the contract made from it and that message: if the message cannot
// be saved, nothing is, and trying again works.
func TestRequestAndItsMessageAreSavedTogether(t *testing.T) {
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
	bus := events.New(events.Config{Brokers: []string{"127.0.0.1:1"}, Enabled: true})
	bus.UseOutbox(outbox.NewStore(pool))
	g.events = bus

	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	allow := func() { exec(`DROP TRIGGER IF EXISTS refuse_requests ON contracts.contract_event_outbox`) }
	refuse := func() {
		exec(`CREATE OR REPLACE FUNCTION contracts.refuse_requests() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'outbox unavailable'; END $$`)
		exec(`CREATE TRIGGER refuse_requests BEFORE INSERT ON contracts.contract_event_outbox FOR EACH ROW
			WHEN (NEW.event_type LIKE 'contracts.requisition.%') EXECUTE FUNCTION contracts.refuse_requests()`)
	}
	allow()
	t.Cleanup(func() {
		p, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
		if err != nil {
			return
		}
		defer p.Close()
		_, _ = p.Exec(context.Background(), `DROP TRIGGER IF EXISTS refuse_requests ON contracts.contract_event_outbox`)
		_, _ = p.Exec(context.Background(), `DROP FUNCTION IF EXISTS contracts.refuse_requests()`)
	})
	sent := func(typ, no string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM contracts.contract_event_outbox WHERE event_type=$1 AND payload->'data'->>'requisitionId'=$2`, typ, no).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	maker := sessionFor("maker@iag.test", "Maker", "requisitions.create", "requisitions.update")
	w := call(g.CreateRequisition, "POST", "/v1/governance/requisitions", `{"title":"Survey","estimate":900,"department":"Works"}`, maker)
	var rq models.GovRequisition
	if err := json.Unmarshal(w.Body.Bytes(), &rq); err != nil || rq.ID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	get := func() *models.GovRequisition {
		t.Helper()
		r, err := gs.GetRequisition(ctx, rq.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	sign := func() int {
		t.Helper()
		r := get()
		d, ok := models.WaitingDesk(models.ChainGovRequisition, r.ChainKey, r.Stage)
		if !ok {
			t.Fatalf("nothing to sign on %+v", r)
		}
		return call(g.AdvanceRequisition, "POST", "/v1/governance/requisitions/"+rq.ID+"/advance", `{}`,
			sessionFor(d.Desk+"@iag.test", d.Desk, "requisitions.update", d.RequiredPerm)).Code
	}
	for {
		r := get()
		if _, more := models.WaitingDesk(models.ChainGovRequisition, r.ChainKey, r.Stage+1); !more {
			break
		}
		if code := sign(); code != 200 {
			t.Fatalf("sign: %d", code)
		}
	}

	before := get()
	refuse()
	if code := sign(); code < 500 {
		t.Fatalf("last approval with no way to tell procurement: %d", code)
	}
	if r := get(); r.Status != before.Status || r.Stage != before.Stage || len(r.Approvals) != len(before.Approvals) || r.ProcurementStatus != "" {
		t.Fatalf("half saved: %+v", r)
	}
	allow()
	if code := sign(); code != 200 {
		t.Fatalf("trying again: %d", code)
	}
	if r := get(); r.Status != "Approved" || r.ProcurementStatus != models.ProcurementAwaiting || sent("contracts.requisition.approved", rq.ID) != 1 {
		t.Fatalf("after approval: %+v, %d messages", r, sent("contracts.requisition.approved", rq.ID))
	}

	exec(`UPDATE gov_requisitions SET procurement_status='` + models.ProcurementApproved + `' WHERE id='` + rq.ID + `'`)
	convert := func() int {
		return call(g.ConvertRequisition, "POST", "/v1/governance/requisitions/"+rq.ID+"/convert", `{}`, maker).Code
	}
	refuse()
	if code := convert(); code < 500 {
		t.Fatalf("convert with no way to tell procurement: %d", code)
	}
	if _, err := gs.GetContract(ctx, rq.No); err == nil || get().Status != "Approved" {
		t.Fatal("a contract was made that procurement was not told about")
	}
	allow()
	if code := convert(); code != 201 || sent("contracts.requisition.converted", rq.ID) != 1 {
		t.Fatalf("converting again: %d", code)
	}
}
