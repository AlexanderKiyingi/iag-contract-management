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
