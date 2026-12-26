package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
)

// HTTP-level checks of governance stage signing against a real database: the
// signer is the verified session (never the body's `by`), each stage needs its
// own permission, and segregation of duties holds across old and new records.

func govHTTPFixture(t *testing.T) (*GovernanceController, *persistence.GovStore, context.Context) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set — skipping governance HTTP tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	pg, err := persistence.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pg.Close)
	for _, tbl := range []string{"gov_payments", "gov_variations", "gov_requisitions", "gov_milestones", "gov_contracts"} {
		if _, err := pg.Pool.Exec(ctx, "TRUNCATE TABLE "+tbl+" RESTART IDENTITY CASCADE"); err != nil {
			t.Fatalf("truncate %s: %v", tbl, err)
		}
	}
	gs := persistence.NewGovStore(pg.Pool)
	if err := gs.LoadApprovalChains(ctx); err != nil {
		t.Fatalf("load matrix: %v", err)
	}
	t.Cleanup(models.ResetGovernanceChains)
	return NewGovernanceController(models.NewStore(nil), gs, nil, nil, nil), gs, ctx
}

func sessionFor(email, name string, perms ...string) models.Session {
	return models.Session{Email: email, DisplayName: name, UserID: "uid-" + email, Role: "manager",
		Groups: []string{"staff"}, Permissions: perms}
}

func call(h http.HandlerFunc, method, path, body string, sess models.Session) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r = r.WithContext(models.WithRequestSession(r.Context(), sess))
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestGovernanceHTTP_StagePermissionAndIdentity(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)

	alice := models.GovActorFromSession(sessionFor("alice@iag.test", "Alice"))
	rq := models.NewRequisition(models.NewGovID("GREQ"), "REQ-HTTP-1", "Survey", 10, alice, "now")
	if _, err := gs.CreateRequisition(ctx, rq); err != nil {
		t.Fatal(err)
	}
	adv := "/v1/governance/requisitions/" + rq.ID + "/advance"

	// The coarse module permission alone no longer signs a stage.
	bobNoStage := sessionFor("bob@iag.test", "Bob", "requisitions.update")
	w := call(g.AdvanceRequisition, "POST", adv, `{}`, bobNoStage)
	if w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "contracts.approve_requisition_department_head") ||
		!strings.Contains(w.Body.String(), "Department Head") {
		t.Fatalf("advance without the stage permission: %d %s", w.Code, w.Body)
	}
	// The coarse gate still applies before the stage gate.
	w = call(g.AdvanceRequisition, "POST", adv, `{}`,
		sessionFor("bob@iag.test", "Bob", "contracts.approve_requisition_department_head"))
	if w.Code != http.StatusForbidden {
		t.Fatalf("stage permission without requisitions.update: %d", w.Code)
	}

	// Bob holds the stage and names Alice in the body: Bob signs, not Alice.
	bob := sessionFor("bob@iag.test", "Bob", "requisitions.update", "contracts.approve_requisition_department_head",
		"contracts.approve_requisition_finance")
	w = call(g.AdvanceRequisition, "POST", adv, `{"by":"alice@iag.test"}`, bob)
	if w.Code != http.StatusOK {
		t.Fatalf("holder advance: %d %s", w.Code, w.Body)
	}
	var got models.GovRequisition
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if a := got.Approvals[1]; a.By != "Bob" || a.ByID != "bob@iag.test" {
		t.Fatalf("stored signer = %+v, want Bob / bob@iag.test", a)
	}

	// Bob cannot sign the next stage by claiming to be someone else.
	w = call(g.AdvanceRequisition, "POST", adv, `{"by":"carol@iag.test"}`, bob)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "segregation of duties") {
		t.Fatalf("impersonating to dodge segregation: %d %s", w.Code, w.Body)
	}

	// A record from before byId existed names Bob only by display name.
	stored, _ := gs.GetRequisition(ctx, rq.ID)
	stored.Approvals[1] = models.VariationApproval{Step: "Department Head", By: "Bob", Date: "old"}
	if _, err := gs.UpdateRequisition(ctx, *stored, stored.Stage, stored.Status); err != nil {
		t.Fatal(err)
	}
	w = call(g.AdvanceRequisition, "POST", adv, `{}`, bob)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "segregation of duties") {
		t.Fatalf("legacy display-name signer on the next stage: %d %s", w.Code, w.Body)
	}

	// A session with no identity cannot sign at all.
	anon := models.Session{Role: "manager", Permissions: []string{"requisitions.update", "contracts.approve_requisition_finance"}}
	if w = call(g.AdvanceRequisition, "POST", adv, `{"by":"carol@iag.test"}`, anon); w.Code != http.StatusForbidden {
		t.Fatalf("anonymous advance: %d %s", w.Code, w.Body)
	}

	// Carol holds Finance: she advances.
	carol := sessionFor("carol@iag.test", "Carol", "requisitions.update", "contracts.approve_requisition_finance")
	if w = call(g.AdvanceRequisition, "POST", adv, `{}`, carol); w.Code != http.StatusOK {
		t.Fatalf("carol at Finance: %d %s", w.Code, w.Body)
	}

	// Reject at Management needs Management's permission.
	rej := "/v1/governance/requisitions/" + rq.ID + "/reject"
	if w = call(g.RejectRequisition, "POST", rej, `{"reason":"no"}`, carol); w.Code != http.StatusForbidden ||
		!strings.Contains(w.Body.String(), "contracts.approve_requisition_management") {
		t.Fatalf("reject without the stage permission: %d %s", w.Code, w.Body)
	}
	dan := sessionFor("dan@iag.test", "Dan", "requisitions.update", "contracts.approve_requisition_management")
	if w = call(g.RejectRequisition, "POST", rej, `{"reason":"no budget","by":"alice@iag.test"}`, dan); w.Code != http.StatusOK {
		t.Fatalf("reject by holder: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if a := got.Approvals[3]; got.Status != "Rejected" || a.ByID != "dan@iag.test" || a.Note != "no budget" {
		t.Fatalf("after reject: %s %+v", got.Status, a)
	}
}

func TestGovernanceHTTP_ApprovalChainAdminAPI(t *testing.T) {
	g, gs, ctx := govHTTPFixture(t)
	t.Cleanup(func() {
		for _, c := range models.DefaultGovernanceChains() {
			_, _ = gs.ReplaceApprovalChain(context.Background(), c)
		}
	})

	base := "/v1/governance/approval-chains"
	if w := call(g.ListApprovalChains, "GET", base, "", sessionFor("x@iag.test", "X", "requisitions.update")); w.Code != http.StatusForbidden {
		t.Fatalf("list without %s: %d", models.PermManageApprovalChains, w.Code)
	}
	admin := sessionFor("ops@iag.test", "Ops", models.PermManageApprovalChains)
	w := call(g.ListApprovalChains, "GET", base, "", admin)
	var list struct {
		Items []models.GovApprovalChain `json:"items"`
		Live  []models.GovApprovalChain `json:"live"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 3 || len(list.Live) != 3 {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if w = call(g.GetApprovalChain, "GET", base+"/gov.variation", "", admin); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "contracts.approve_variation_procurement") {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}
	if w = call(g.GetApprovalChain, "GET", base+"/gov.nope", "", admin); w.Code != http.StatusNotFound {
		t.Fatalf("get unknown: %d", w.Code)
	}

	// Invalid: a desk without a permission.
	bad := `{"desks":[{"desk":"Project Manager","requiredPerm":"contracts.approve_variation_project_manager"},{"desk":"Management","requiredPerm":""}]}`
	if w = call(g.PutApprovalChain, "PUT", base+"/gov.variation", bad, admin); w.Code != http.StatusBadRequest {
		t.Fatalf("put invalid: %d %s", w.Code, w.Body)
	}

	// In flight: a pending variation blocks a structural edit (409) but not a
	// tightening one.
	c, err := gs.CreateContract(ctx, models.GovContract{ID: models.NewGovID("GCT"), Number: "GC-HTTP-1", Name: "X", Status: models.GovDraft})
	if err != nil {
		t.Fatal(err)
	}
	v := models.NewVariation(models.NewGovID("GVAR"), c.ID, "VO-1", "T", 1, 0, "", "", "",
		models.GovActorFromSession(sessionFor("pm@iag.test", "PM")), "now")
	if _, err := gs.CreateVariation(ctx, v); err != nil {
		t.Fatal(err)
	}
	twoDesks := `{"desks":[{"desk":"Project Manager","requiredPerm":"contracts.approve_variation_project_manager"},{"desk":"Management","requiredPerm":"contracts.approve_variation_management"}]}`
	if w = call(g.PutApprovalChain, "PUT", base+"/gov.variation", twoDesks, admin); w.Code != http.StatusConflict {
		t.Fatalf("structural put in flight: %d %s", w.Code, w.Body)
	}
	tighten := `{"desks":[
		{"desk":"Project Manager","requiredPerm":"contracts.approve_variation_project_manager","allowRequester":true},
		{"desk":"Department Head","requiredPerm":"contracts.approve_variation_department_head","rolePatterns":["^dept-heads$"],"allowRequester":true},
		{"desk":"Procurement","requiredPerm":"contracts.approve_variation_procurement","allowRequester":true},
		{"desk":"Management","requiredPerm":"contracts.approve_variation_management","allowRequester":true}]}`
	if w = call(g.PutApprovalChain, "PUT", base+"/gov.variation", tighten, admin); w.Code != http.StatusOK {
		t.Fatalf("tightening put in flight: %d %s", w.Code, w.Body)
	}
	// Live immediately: a staff-group holder of the permission is now refused
	// at Department Head by role.
	dh := sessionFor("dh@iag.test", "DH", "variations.update", "contracts.approve_variation_department_head")
	w = call(g.AdvanceVariation, "POST", "/v1/governance/variations/"+v.ID+"/advance", `{}`, dh)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "^dept-heads$") {
		t.Fatalf("advance after tightening: %d %s", w.Code, w.Body)
	}
	dh.Groups = []string{"dept-heads"}
	if w = call(g.AdvanceVariation, "POST", "/v1/governance/variations/"+v.ID+"/advance", `{}`, dh); w.Code != http.StatusOK {
		t.Fatalf("advance by a dept-heads member: %d %s", w.Code, w.Body)
	}

	if w = call(g.ReloadApprovalChains, "POST", base+"/reload", "", admin); w.Code != http.StatusOK {
		t.Fatalf("reload: %d %s", w.Code, w.Body)
	}
}
