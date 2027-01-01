package controllers

import (
	"net/http"
	"testing"
)

// The activity log names whoever is signed in, not the project manager typed on
// the contract.
func TestContractActivityNamesTheSignedInUser(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	sess := sessionFor("ann@example.com", "Ann Actor", "contracts.create", "contracts.update", "contracts.read")

	w := call(g.CreateContract, http.MethodPost, "/v1/governance/contracts", `{"name":"Fence","pm":"Typed Owner","value":1}`, sess)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	list, err := gs.ListContracts(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	w = call(g.PatchContract, http.MethodPatch, "/v1/governance/contracts/"+list[0].ID, `{"status":"Under Review"}`, sess)
	if w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	c, err := gs.GetContract(ctx, list[0].ID)
	if err != nil || len(c.Activity) != 2 {
		t.Fatalf("activity: %+v %v", c, err)
	}
	for _, a := range c.Activity {
		if a.Actor != "Ann Actor" {
			t.Errorf("%q recorded as %q, want the signed-in user", a.Action, a.Actor)
		}
	}
	if c.PM != "Typed Owner" {
		t.Errorf("pm = %q", c.PM)
	}
}

// A renewal overwrites the end date and the value; the log keeps the old term.
// Edits to a draft, and saves that move neither, add nothing.
func TestRenewalKeepsTheOldTerm(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	sess := sessionFor("ann@example.com", "Ann Actor", "contracts.create", "contracts.update", "contracts.read")
	w := call(g.CreateContract, http.MethodPost, "/v1/governance/contracts",
		`{"name":"Fence","value":900000,"currency":"UGX","startDate":"2026-01-01","endDate":"2026-12-31"}`, sess)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	list, err := gs.ListContracts(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	for _, body := range []string{
		`{"value":1000000}`,
		`{"status":"Under Review"}`,
		`{"endDate":"2027-12-31","plannedCompletion":"2027-12-31","value":1250000}`,
		`{"endDate":"2027-12-31","value":1250000,"location":"Yard"}`,
	} {
		if w = call(g.PatchContract, http.MethodPatch, "/v1/governance/contracts/"+list[0].ID, body, sess); w.Code != http.StatusOK {
			t.Fatalf("patch %s: %d %s", body, w.Code, w.Body)
		}
	}
	c, err := gs.GetContract(ctx, list[0].ID)
	if err != nil || len(c.Activity) != 3 {
		t.Fatalf("activity: %+v %v", c, err)
	}
	want := "Terms changed: end date 2026-12-31 → 2027-12-31; value UGX 1,000,000 → UGX 1,250,000"
	if last := c.Activity[2]; last.Action != want || last.Actor != "Ann Actor" {
		t.Errorf("logged %q by %q, want %q", last.Action, last.Actor, want)
	}
}
