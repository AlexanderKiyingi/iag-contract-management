package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
)

const reqBase = "/v1/governance/requests"

// With REQUESTS_ON_PLATFORM off (the default) every write is refused with a 409
// that says why, before anything is read or written; the reads stay on.
func TestRequests_SwitchOffRefusesEveryWrite(t *testing.T) {
	g := NewGovernanceController(models.NewStore(nil), nil, nil, nil, nil)
	if g.RequestsOn() {
		t.Fatal("requests must be off by default")
	}
	all := sessionFor("root@iag.test", "Root", models.PermManageRequests, models.PermViewRequests,
		models.RequestDeskPermission("accounts"), models.RequestDeskPermission("finance"))
	writes := map[string]http.HandlerFunc{
		"":           g.CreateRequest,
		"/R":         g.PatchRequest,
		"/R/submit":  g.SubmitRequest,
		"/R/approve": g.ApproveRequest,
		"/R/pay":     g.PayRequest,
		"/R/reject":  g.RejectRequest,
		"/R/amend":   g.AmendRequest,
		"/R/cancel":  g.CancelRequest,
		"/R/issue":   g.IssueRequest,
		"/R/return":  g.ReturnRequest,
	}
	for suffix, h := range writes {
		method := "POST"
		if suffix == "/R" {
			method = "PATCH"
		}
		w := call(h, method, reqBase+suffix, `{"category":"General","subject":"x"}`, all)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "approved in the ERP") {
			t.Errorf("%s %s%s: %d %s", method, reqBase, suffix, w.Code, w.Body)
		}
	}
}

type reqFixture struct {
	g    *GovernanceController
	gs   *persistence.GovStore
	ctx  context.Context
	pool *pgxpool.Pool
}

func requestsFixture(t *testing.T) reqFixture {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set — skipping request HTTP tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	pg, err := persistence.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	if _, err := pg.Pool.Exec(ctx, "TRUNCATE TABLE gov_request_steps, gov_general_requests RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	gs := persistence.NewGovStore(pg.Pool)
	if err := gs.UseChainStore(ctx); err != nil {
		t.Fatalf("chain store: %v", err)
	}
	t.Cleanup(models.ResetGovernanceChains)
	g := NewGovernanceController(models.NewStore(nil), gs, nil, nil, nil)
	g.UseRequests(true)
	return reqFixture{g, gs, ctx, pg.Pool}
}

func holder(email, group string, perms ...string) models.Session {
	s := sessionFor(email, email, perms...)
	s.Role = "user"
	s.Groups = []string{group}
	return s
}

func decode(t *testing.T, body []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(body, into); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

func TestRequests_HTTPWalkToPaid(t *testing.T) {
	x := requestsFixture(t)
	view := models.PermViewRequests
	alice := sessionFor("alice@iag.test", "Alice", view, models.PermManageRequests)
	aa := holder("aa@iag.test", "Accounts Assistant", view, models.RequestDeskPermission("accounts"))
	cfo := holder("cfo@iag.test", "CFO", view, models.RequestDeskPermission("cfo"))
	ceo := holder("ceo@iag.test", "CEO", view, models.RequestDeskPermission("ceo"))
	fin := holder("fin@iag.test", "Finance Manager", view, models.RequestDeskPermission("finance"))
	nobody := sessionFor("n@iag.test", "N")

	// Reads need the view permission.
	if w := call(x.g.ListRequests, "GET", reqBase, "", nobody); w.Code != http.StatusForbidden {
		t.Fatalf("list without permission: %d", w.Code)
	}
	if w := call(x.g.CreateRequest, "POST", reqBase, `{"category":"General","subject":"Roof"}`, sessionFor("v@iag.test", "V", view)); w.Code != http.StatusForbidden {
		t.Fatalf("create without manage: %d", w.Code)
	}
	if w := call(x.g.CreateRequest, "POST", reqBase, `{"category":"Leave","subject":"x"}`, alice); w.Code != http.StatusBadRequest {
		t.Fatalf("another service's category: %d %s", w.Code, w.Body)
	}
	if w := call(x.g.CreateRequest, "POST", reqBase, `{"category":"General","subject":"x","id":"abc"}`, alice); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown key: %d", w.Code)
	}

	w := call(x.g.CreateRequest, "POST", reqBase, `{"category":"Payment (IPC)","subject":"Roof sheets","amount":1500000,"department":"Works"}`, alice)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var d struct {
		Reference string `json:"reference"`
		Status    string `json:"status"`
		ChainKey  string `json:"chainKey"`
		WaitingOn string `json:"waitingOn"`
		ID        string `json:"id"`
	}
	decode(t, w.Body.Bytes(), &d)
	if d.Reference != "GREQ-0001" || d.Status != "Draft" || !strings.HasPrefix(d.ChainKey, "request.general@") || d.ID != "" {
		t.Fatalf("created: %+v (%s)", d, w.Body)
	}
	if regexp.MustCompile(`"id":"[0-9a-f]{8}-`).MatchString(w.Body.String()) {
		t.Errorf("a database id is on screen: %s", w.Body)
	}
	p := reqBase + "/" + d.Reference
	do := func(h http.HandlerFunc, verb, body string, s models.Session) *httpResult {
		path := p + "/" + verb
		rec := call(h, "POST", path, body, s)
		return &httpResult{rec.Code, rec.Body.String()}
	}
	want := func(r *httpResult, code int, what string) {
		t.Helper()
		if r.code != code {
			t.Fatalf("%s: %d %s, want %d", what, r.code, r.body, code)
		}
	}

	// Edit while a draft; a stranger cannot.
	if rec := call(x.g.PatchRequest, "PATCH", p, `{"subject":"Roofing sheets"}`, aa); rec.Code == http.StatusOK {
		t.Fatal("a stranger edited a draft")
	}
	if rec := call(x.g.PatchRequest, "PATCH", p, `{"subject":"Roofing sheets"}`, alice); rec.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body)
	}
	want(do(x.g.ApproveRequest, "approve", `{}`, aa), http.StatusConflict, "approve a draft")
	want(do(x.g.SubmitRequest, "submit", `{}`, alice), http.StatusOK, "submit")

	// Wrong desk, wrong permission, the raiser.
	want(do(x.g.ApproveRequest, "approve", `{}`, cfo), http.StatusOK, "the CFO signs first (skips Accounts Assistant and CSOO)")
	rec := call(x.g.GetRequest, "GET", p, "", nobody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("get without permission: %d", rec.Code)
	}
	rec = call(x.g.GetRequest, "GET", p, "", ceo)
	var got struct {
		Status    string `json:"status"`
		WaitingOn string `json:"waitingOn"`
		Skipped   string `json:"skippedSteps"`
		Tracker   struct {
			Steps []struct {
				ID      string `json:"id"`
				Done    bool   `json:"done"`
				Current bool   `json:"current"`
			} `json:"steps"`
		} `json:"tracker"`
		Actions struct {
			CanApprove bool `json:"canApprove"`
			OnYours    bool `json:"onYourDesk"`
		} `json:"actions"`
		Signoffs []struct{ Desk, By string } `json:"signoffs"`
	}
	decode(t, rec.Body.Bytes(), &got)
	if got.Status != "CFO Approved" || got.WaitingOn != "CEO" || got.Skipped != "Accounts Assistant, CSOO" || !got.Actions.CanApprove || !got.Actions.OnYours {
		t.Fatalf("after the CFO: %+v", got)
	}
	want(do(x.g.ApproveRequest, "approve", `{}`, aa), http.StatusForbidden, "a desk already passed")
	want(do(x.g.ApproveRequest, "approve", `{}`, alice), http.StatusForbidden, "the raiser")
	want(do(x.g.PayRequest, "pay", `{"paymentReference":"X"}`, fin), http.StatusConflict, "pay before the CEO")
	want(do(x.g.ApproveRequest, "approve", `{}`, ceo), http.StatusOK, "ceo")
	want(do(x.g.PayRequest, "pay", `{"paymentReference":"X"}`, ceo), http.StatusForbidden, "the CEO pays")
	want(do(x.g.PayRequest, "pay", `{}`, fin), http.StatusBadRequest, "pay with no reference")
	want(do(x.g.RejectRequest, "reject", `{"comment":"no"}`, fin), http.StatusForbidden, "reject at the pay desk")
	want(do(x.g.PayRequest, "pay", `{"paymentReference":"BANK-1"}`, fin), http.StatusOK, "pay")
	rec = call(x.g.GetRequest, "GET", p, "", fin)
	decode(t, rec.Body.Bytes(), &got)
	if got.Status != "Paid" || got.WaitingOn != "Paid" {
		t.Fatalf("paid: %+v", got)
	}
	for _, s := range got.Tracker.Steps {
		if !s.Done || s.Current {
			t.Errorf("tracker step %+v", s)
		}
	}

	// History and list.
	rec = call(x.g.RequestHistory, "GET", p+"/history", "", fin)
	var hist struct {
		Items []struct {
			Action string `json:"action"`
			Desk   string `json:"desk"`
		} `json:"items"`
	}
	decode(t, rec.Body.Bytes(), &hist)
	if rec.Code != 200 || len(hist.Items) != 6 {
		t.Errorf("history: %d %s", rec.Code, rec.Body)
	}
	rec = call(x.g.ListRequests, "GET", reqBase+"?status=Paid&category=Payment+(IPC)", "", fin)
	var list struct {
		Items []struct{ Reference string } `json:"items"`
		Meta  struct{ Total int }          `json:"meta"`
	}
	decode(t, rec.Body.Bytes(), &list)
	if rec.Code != 200 || list.Meta.Total != 1 || list.Items[0].Reference != "GREQ-0001" {
		t.Errorf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := call(x.g.GetRequest, "GET", reqBase+"/GREQ-9999", "", fin); rec.Code != http.StatusNotFound {
		t.Errorf("missing: %d", rec.Code)
	}
	rec = call(x.g.RequestsMeta, "GET", reqBase+"/meta", "", fin)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "request.equipment") {
		t.Errorf("meta: %d %s", rec.Code, rec.Body)
	}
}

type httpResult struct {
	code int
	body string
}

// A request already submitted keeps the chain version it began on when the chain
// is changed and confirmed; a request raised afterwards takes the new version.
func TestRequests_PinnedAcrossAConfirmedChainChange(t *testing.T) {
	x := requestsFixture(t)
	view := models.PermViewRequests
	alice := sessionFor("alice@iag.test", "Alice", view, models.PermManageRequests)
	aa := holder("aa@iag.test", "Accounts Assistant", view, models.RequestDeskPermission("accounts"))
	csoo := holder("csoo@iag.test", "CSOO", view, models.RequestDeskPermission("csoo"))

	create := func(subject string) string {
		w := call(x.g.CreateRequest, "POST", reqBase, `{"category":"General","subject":"`+subject+`","amount":10}`, alice)
		var d struct{ Reference string }
		decode(t, w.Body.Bytes(), &d)
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		return d.Reference
	}
	verb := func(h http.HandlerFunc, ref, v string, s models.Session) int {
		return call(h, "POST", reqBase+"/"+ref+"/"+v, `{}`, s).Code
	}
	chainOf := func(ref string) string {
		var d struct {
			ChainKey string `json:"chainKey"`
			Status   string `json:"status"`
		}
		w := call(x.g.GetRequest, "GET", reqBase+"/"+ref, "", alice)
		decode(t, w.Body.Bytes(), &d)
		return d.ChainKey + "|" + d.Status
	}

	st := x.gs.ChainStore()
	def, err := st.ActiveOne(x.ctx, "request.general")
	if err != nil {
		t.Fatal(err)
	}
	hasCSOO := false
	for _, d := range def.Desks {
		hasCSOO = hasCSOO || d.Key == "csoo"
	}
	if !hasCSOO {
		t.Fatal("request.general has no CSOO desk before the test")
	}
	original := def
	original.Desks = append([]chainstore.DeskDef(nil), def.Desks...)
	// Put the chain back afterwards so other tests (and re-runs) see all five desks.
	t.Cleanup(func() {
		if _, err := st.Draft(context.Background(), "request.general", original, "restore@iag.test", "test restore"); err == nil {
			_, _ = st.Confirm(context.Background(), "request.general", "restore2@iag.test", "test restore", true)
		}
	})
	v1 := fmt.Sprintf("request.general@%d", def.Version)
	v2 := fmt.Sprintf("request.general@%d", def.Version+1)
	inFlight := create("Old rules")
	if c := verb(x.g.SubmitRequest, inFlight, "submit", alice); c != 200 {
		t.Fatalf("submit: %d", c)
	}
	if got := chainOf(inFlight); got != v1+"|Submitted" {
		t.Fatalf("pin at submit: %s", got)
	}

	// Edit the chain: drop the CSOO desk (the Accounts Assistant then goes to the CFO).
	var desks []chainstore.DeskDef
	for _, d := range def.Desks {
		if d.Key != "csoo" {
			desks = append(desks, d)
		}
	}
	def.Desks = desks
	if _, err := st.Draft(x.ctx, "request.general", def, "ops@iag.test", "drop the CSOO"); err != nil {
		t.Fatalf("draft: %v", err)
	}
	if _, err := st.Confirm(x.ctx, "request.general", "ops@iag.test", "", true); err == nil {
		t.Fatal("the author confirmed their own money chain change")
	}
	if _, err := st.Confirm(x.ctx, "request.general", "second@iag.test", "ok", true); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	x.gs.RefreshChains(x.ctx)

	fresh := create("New rules")
	if c := verb(x.g.SubmitRequest, fresh, "submit", alice); c != 200 {
		t.Fatalf("submit: %d", c)
	}
	if got := chainOf(fresh); got != v2+"|Submitted" {
		t.Fatalf("new request pin: %s", got)
	}

	// The in-flight request still walks v1: Accounts Assistant, then the CSOO desk.
	if c := verb(x.g.ApproveRequest, inFlight, "approve", aa); c != 200 {
		t.Fatalf("v1 accounts: %d", c)
	}
	var d struct{ WaitingOn string }
	decode(t, call(x.g.GetRequest, "GET", reqBase+"/"+inFlight, "", alice).Body.Bytes(), &d)
	if d.WaitingOn != "CSOO" {
		t.Fatalf("in-flight request waits on %q, want CSOO (version 1)", d.WaitingOn)
	}
	if c := verb(x.g.ApproveRequest, inFlight, "approve", csoo); c != 200 {
		t.Fatalf("v1 csoo: %d", c)
	}
	// The new one has no CSOO desk: after the Accounts Assistant it waits on the CFO.
	if c := verb(x.g.ApproveRequest, fresh, "approve", aa); c != 200 {
		t.Fatalf("v2 accounts: %d", c)
	}
	decode(t, call(x.g.GetRequest, "GET", reqBase+"/"+fresh, "", alice).Body.Bytes(), &d)
	if d.WaitingOn != "CFO" {
		t.Fatalf("new request waits on %q, want CFO (version 2)", d.WaitingOn)
	}
	if c := verb(x.g.ApproveRequest, fresh, "approve", csoo); c != http.StatusForbidden && c != http.StatusConflict {
		t.Fatalf("the CSOO desk no longer exists in version 2: %d", c)
	}
}

// A request copied in from the monolith has no chain version; it takes the
// active one the first time it is acted on, and startup pinning does not touch
// updated_at.
func TestRequests_CopiedInRequestIsPinnedOnFirstAction(t *testing.T) {
	x := requestsFixture(t)
	_, err := x.pool.Exec(x.ctx, `INSERT INTO gov_general_requests (id, reference, subject, category, status, requested_by, amount)
		VALUES ('11111111-1111-1111-1111-111111111111','REQ-LEGACY-1','Copied','Oral payment','Submitted','Pat',500)`)
	if err != nil {
		t.Fatal(err)
	}
	def, err := x.gs.ChainStore().ActiveOne(x.ctx, "request.general")
	if err != nil {
		t.Fatal(err)
	}
	cur := fmt.Sprintf("request.general@%d", def.Version)
	n, err := x.gs.PinOpenRequests(x.ctx)
	if err != nil || n != 1 {
		t.Fatalf("pin open: %d %v", n, err)
	}
	var key string
	var edited *time.Time
	if err := x.pool.QueryRow(x.ctx, `SELECT chain_key, platform_edited_at FROM gov_general_requests WHERE reference='REQ-LEGACY-1'`).Scan(&key, &edited); err != nil {
		t.Fatal(err)
	}
	if key != cur || edited != nil {
		t.Fatalf("pinned %q edited %v: pinning must not mark the row as platform-edited", key, edited)
	}
	aa := holder("aa@iag.test", "Accounts Assistant", models.PermViewRequests, models.RequestDeskPermission("accounts"))
	if c := call(x.g.ApproveRequest, "POST", reqBase+"/REQ-LEGACY-1/approve", `{}`, aa).Code; c != 200 {
		t.Fatalf("approve a copied-in request: %d", c)
	}
}
