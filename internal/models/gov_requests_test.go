package models

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
)

// ---- helpers ----

var reqNow = time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)

func reqFlow(t *testing.T, base string) RequestFlow {
	t.Helper()
	eng := DefaultRequestEngine()
	ch, ok := eng.Registry().Get(base)
	if !ok {
		t.Fatalf("no built-in chain %s", base)
	}
	return RequestFlow{Key: base, Chain: ch, Engine: eng, Skippable: DefaultRequestSkippable()}
}

// person holds the given roles and every permission, unless perms are named.
func person(id string, roles ...string) GovActor {
	return GovActor{ID: id, Email: id, DisplayName: id, Roles: roles, HasPerm: func(string) bool { return true }}
}

func personWith(id string, perms []string, roles ...string) GovActor {
	a := person(id, roles...)
	a.HasPerm = func(c string) bool {
		for _, p := range perms {
			if p == c {
				return true
			}
		}
		return false
	}
	return a
}

var (
	alice = person("alice@iag.test", "staff")
	aa    = person("aa@iag.test", "Accounts Assistant")
	csoo  = person("csoo@iag.test", "CSOO")
	cfo   = person("cfo@iag.test", "Chief Financial Officer")
	ceo   = person("ceo@iag.test", "CEO")
	fin   = person("fin@iag.test", "Finance Manager")
	admin = func() GovActor { a := person("root@iag.test", "staff"); a.Admin = true; return a }()
)

// raise builds a Draft by alice, submitted unless draft is true.
func raise(t *testing.T, f RequestFlow, category string, amount float64, submit bool) (*GovRequest, []RequestStep) {
	t.Helper()
	in := GovRequestInput{Category: &category, Subject: ptr("Roofing sheets"), Amount: &amount}
	r, err := NewGovRequest("GREQ-0001", f.Key, in, alice, reqNow)
	if err != nil {
		t.Fatal(err)
	}
	if !submit {
		return &r, nil
	}
	if _, err := r.Submit(f, alice, reqNow); err != nil {
		t.Fatal(err)
	}
	return &r, nil
}

func ptr[T any](v T) *T { return &v }

// act applies one approve / pay and appends the step like the store would.
type walker struct {
	t     *testing.T
	f     RequestFlow
	r     *GovRequest
	steps []RequestStep
}

func (w *walker) add(st RequestStep) {
	for _, d := range st.Undoes {
		for i := range w.steps {
			if w.steps[i].Desk == d {
				w.steps[i].Standing = false
			}
		}
	}
	w.steps = append(w.steps, st)
}

func (w *walker) approve(a GovActor) RequestStep {
	w.t.Helper()
	st, err := w.r.Approve(w.f, a, RequestActionInput{}, w.steps, reqNow)
	if err != nil {
		w.t.Fatalf("%s approve at %q: %v", a.ID, w.r.Status, err)
	}
	w.add(st)
	return st
}

func (w *walker) mustStatus(want string) {
	w.t.Helper()
	if w.r.Status != want {
		w.t.Fatalf("status %q, want %q", w.r.Status, want)
	}
}

func newWalker(t *testing.T, category string, amount float64) *walker {
	f := reqFlow(t, ChainRequestGeneral)
	if CanonicalRequestCategory(category) == ReqCatEquipment {
		f = reqFlow(t, ChainRequestEquipment)
	}
	r, _ := raise(t, f, category, amount, true)
	return &walker{t: t, f: f, r: r}
}

// ---- the chain is the monolith's ----

// The statuses and steps the ERP monolith's chain carries (iag-erp-api
// internal/approvalchain/chain.go: Statuses, nextStatus, LabelNoPM, stageLabel,
// AdvanceActionLabelForStage). If the monolith's chain changes, this changes.
func TestRequestChainsMatchTheMonolith(t *testing.T) {
	wantSteps := []struct{ key, label, status, action string }{
		{"accounts", "Accounts Assistant", "Accounts Assistant Approved", "Approve (Accounts Assistant)"},
		{"csoo", "CSOO", "CSOO Approved", "Approve (CSOO)"},
		{"cfo", "CFO", "CFO Approved", "Approve (CFO)"},
		{"ceo", "CEO", "CEO Approved", "Approve (CEO)"},
		{"finance", "Finance", "Paid", "Make payment"},
	}
	defs := RequestChainDefaults()
	if len(defs) != 2 || defs[0].Chain.Key != ChainRequestGeneral || defs[1].Chain.Key != ChainRequestEquipment {
		t.Fatalf("chains = %+v", defs)
	}
	for _, d := range defs {
		c := d.Chain
		if c.Label != "Requestor → Accounts Assistant → CSOO → CFO → CEO → Finance → Paid" {
			t.Errorf("%s label %q", c.Key, c.Label)
		}
		if c.TerminalLabel != "Paid" {
			t.Errorf("%s terminal %q", c.Key, c.TerminalLabel)
		}
		if !d.MovesMoney {
			t.Errorf("%s must move money (second person confirms changes)", c.Key)
		}
		if !c.NoRepeatApprover {
			t.Errorf("%s must be one approver per request", c.Key)
		}
		if len(c.Desks) != len(wantSteps) {
			t.Fatalf("%s has %d desks", c.Key, len(c.Desks))
		}
		for i, w := range wantSteps {
			g := c.Desks[i]
			if string(g.Key) != w.key || g.Label != w.label || g.PassedStatus() != w.status || g.Action() != w.action {
				t.Errorf("%s desk %d = %s/%s/%s/%s, want %+v", c.Key, i, g.Key, g.Label, g.PassedStatus(), g.Action(), w)
			}
			if g.RequiredPerm != RequestDeskPermission(w.key) {
				t.Errorf("%s desk %s perm %q", c.Key, w.key, g.RequiredPerm)
			}
			if g.MinAmount != 0 {
				t.Errorf("%s desk %s is value-banded", c.Key, w.key)
			}
		}
		// Skippable: every desk but CEO and Finance.
		def := chainstore.FromChain(c)
		_ = def
		reg := approvalchain.MustRegistry(c)
		ch, _ := reg.Get(c.Key)
		if got := RequestStatuses(ch); !reflect.DeepEqual(got, MonolithRequestStatuses) {
			t.Errorf("%s statuses\n got %q\nwant %q", c.Key, got, MonolithRequestStatuses)
		}
	}
	if got := DefaultRequestSkippable(); !reflect.DeepEqual(got, map[string]bool{"accounts": true, "csoo": true, "cfo": true}) {
		t.Errorf("skippable = %v", got)
	}
	// The status list the monolith ships, less its legacy PM / GM entries.
	want := []string{"Draft", "Returned for Amendment", "Submitted", "Accounts Assistant Approved", "CSOO Approved",
		"CFO Approved", "CEO Approved", "Paid", "Rejected", "Cancelled"}
	if !reflect.DeepEqual(MonolithRequestStatuses, want) {
		t.Errorf("MonolithRequestStatuses drifted: %q", MonolithRequestStatuses)
	}
}

func TestRequestChainsBuildAndSeed(t *testing.T) {
	for _, d := range RequestChainDefaults() {
		if _, err := approvalchain.NewRegistry(d.Chain); err != nil {
			t.Fatalf("%s does not compile: %v", d.Chain.Key, err)
		}
		def := chainstore.FromChain(d.Chain)
		def.MovesMoney = d.MovesMoney
		for i := range def.Desks {
			def.Desks[i].Skippable = DefaultRequestSkippable()[def.Desks[i].Key]
		}
		if err := ValidateRequestChainDef(def); err != nil {
			t.Fatalf("%s seed fails its own validation: %v", d.Chain.Key, err)
		}
	}
}

func TestRequestPermissionsAreInTheCatalogue(t *testing.T) {
	known := knownPermissionSet()
	want := []string{
		"contracts.view_requests", "contracts.manage_requests",
		"contracts.approve_request_accounts", "contracts.approve_request_csoo", "contracts.approve_request_cfo",
		"contracts.approve_request_ceo", "contracts.approve_request_finance",
	}
	registered := map[string]bool{}
	for _, d := range PermissionDescriptors() {
		registered[d.Name] = true
	}
	for _, p := range want {
		if !known[p] || !registered[p] {
			t.Errorf("%s is not registered with auth / in the catalogue", p)
		}
	}
	for _, d := range RequestChainDefaults()[0].Chain.Desks {
		if !known[d.RequiredPerm] {
			t.Errorf("desk %s requires unknown permission %s", d.Key, d.RequiredPerm)
		}
	}
}

func TestRequestCategoriesPickTheChain(t *testing.T) {
	cases := map[string]struct {
		chain string
		owned bool
	}{
		"General": {ChainRequestGeneral, true}, "Payment (IPC)": {ChainRequestGeneral, true},
		"Oral payment": {ChainRequestGeneral, true}, "": {ChainRequestGeneral, true},
		"some legacy category": {ChainRequestGeneral, true},
		"Equipment / vehicle":  {ChainRequestEquipment, true}, " equipment/vehicle ": {ChainRequestEquipment, true},
		"Material requisition": {"", false}, "Fuel": {"", false}, "Trip": {"", false},
		"Vehicle maintenance": {"", false}, "Leave": {"", false},
	}
	for cat, want := range cases {
		key, owned := RequestChainForCategory(cat)
		if key != want.chain || owned != want.owned {
			t.Errorf("%q -> %q,%v want %q,%v", cat, key, owned, want.chain, want.owned)
		}
	}
	if _, err := NewGovRequest("GREQ-1", "", GovRequestInput{Category: ptr("Leave"), Subject: ptr("x")}, alice, reqNow); err == nil {
		t.Error("a leave request was accepted: it belongs to another service")
	}
	if _, err := NewGovRequest("GREQ-1", "", GovRequestInput{Subject: ptr("x")}, alice, reqNow); err == nil {
		t.Error("a request with no category was accepted")
	}
}

func TestRequestPositionReadsTheMonolithsStatuses(t *testing.T) {
	f := reqFlow(t, ChainRequestGeneral)
	cases := []struct {
		status string
		phase  RequestPhase
		desk   int
	}{
		{"Draft", PhaseRequestor, 0}, {"", PhaseRequestor, 0}, {"Returned for Amendment", PhaseRequestor, 0},
		{"Submitted", PhaseDesk, 0}, {"Pending", PhaseDesk, 0}, {"PM Approved", PhaseDesk, 0},
		{"Accounts Assistant Approved", PhaseDesk, 1}, {"GM Approved", PhaseDesk, 1},
		{"CSOO Approved", PhaseDesk, 2}, {"CFO Approved", PhaseDesk, 3}, {"CEO Approved", PhaseDesk, 4},
		{"Paid", PhaseDone, 0}, {"Issued", PhaseDone, 0}, {"Returned", PhaseDone, 0},
		{"Rejected", PhaseRejected, 0}, {"Cancelled", PhaseCancelled, 0}, {"mystery", PhaseUnknown, 0},
	}
	for _, c := range cases {
		p := RequestPosition(f.Chain, c.status)
		if p.Phase != c.phase || (c.phase == PhaseDesk && p.Desk != c.desk) {
			t.Errorf("%q -> %+v, want phase %d desk %d", c.status, p, c.phase, c.desk)
		}
	}
	for want, status := range map[string]string{
		"Requestor (submit)": "Draft", "Requestor (amend & resubmit)": "Returned for Amendment",
		"Accounts Assistant": "Submitted", "CFO": "CSOO Approved", "Finance (make payment)": "CEO Approved",
		"Paid": "Paid", "Rejected": "Rejected",
	} {
		if got := RequestWaitingOn(f.Chain, status); got != want {
			t.Errorf("waiting on at %q = %q, want %q", status, got, want)
		}
	}
}

func TestRequestTrackerSteps(t *testing.T) {
	f := reqFlow(t, ChainRequestGeneral)
	tr := BuildRequestTracker(f.Key, f.Chain, f.Skippable, "CSOO Approved")
	var ids []string
	cur := ""
	for _, s := range tr.Steps {
		ids = append(ids, s.ID)
		if s.Current {
			cur = s.ID
		}
	}
	if !reflect.DeepEqual(ids, []string{"requestor", "accounts", "csoo", "cfo", "ceo", "finance", "paid"}) || cur != "cfo" {
		t.Errorf("steps %v current %q", ids, cur)
	}
	for _, s := range tr.Steps[:3] {
		if !s.Done {
			t.Errorf("%s should be done", s.ID)
		}
	}
	paid := BuildRequestTracker(f.Key, f.Chain, f.Skippable, "Paid")
	for _, s := range paid.Steps {
		if !s.Done || s.Current {
			t.Errorf("paid: step %+v", s)
		}
	}
	rej := BuildRequestTracker(f.Key, f.Chain, f.Skippable, "Rejected")
	for _, s := range rej.Steps {
		if s.Done || s.Current {
			t.Errorf("rejected: step %+v", s)
		}
	}
	if !tr.Desks[1].Skippable || tr.Desks[3].Skippable {
		t.Errorf("skippable flags %+v", tr.Desks)
	}
}

// ---- walking the chain ----

func TestRequestWalksEveryDeskToPaid(t *testing.T) {
	for _, cat := range []string{ReqCatGeneral, ReqCatPaymentIPC, ReqCatOral, ReqCatEquipment} {
		w := newWalker(t, cat, 2_500_000)
		w.mustStatus("Submitted")
		w.approve(aa)
		w.mustStatus("Accounts Assistant Approved")
		w.approve(csoo)
		w.mustStatus("CSOO Approved")
		w.approve(cfo)
		w.mustStatus("CFO Approved")
		w.approve(ceo)
		w.mustStatus("CEO Approved")
		if _, err := w.r.Approve(w.f, fin, RequestActionInput{}, w.steps, reqNow); err == nil {
			t.Fatalf("%s: approve at the payment desk must point at pay", cat)
		}
		st, err := w.r.Pay(w.f, fin, RequestActionInput{PaymentReference: "BANK-77"}, w.steps, reqNow)
		if err != nil {
			t.Fatalf("%s: pay: %v", cat, err)
		}
		w.add(st)
		w.mustStatus("Paid")
		if w.r.SettledWithoutPayment || w.r.PaymentReference != "BANK-77" || w.r.PaidBy == nil || *w.r.PaidBy != "fin@iag.test" {
			t.Errorf("%s: paid stamps %+v", cat, w.r)
		}
		so := w.r.Signoffs(w.f.Chain, w.steps)
		var got []string
		for _, s := range so {
			got = append(got, s.Desk+":"+s.By)
		}
		want := []string{"accounts:aa@iag.test", "csoo:csoo@iag.test", "cfo:cfo@iag.test", "ceo:ceo@iag.test", "finance:fin@iag.test"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: signoffs %v", cat, got)
		}
		if w.r.ApprovedByCSOO == nil || w.r.ApprovedByCFO == nil || w.r.ApprovedByAccounts == nil || w.r.ApprovedByCEO == nil {
			t.Errorf("%s: stamp columns missing %+v", cat, w.r)
		}
		if _, err := w.r.Approve(w.f, ceo, RequestActionInput{}, w.steps, reqNow); err == nil {
			t.Errorf("%s: a paid request was approved again", cat)
		}
	}
}

func TestEachDeskNeedsItsOwnHolderAndPermission(t *testing.T) {
	w := newWalker(t, ReqCatGeneral, 100)
	// Waiting on Accounts Assistant: someone with no desk cannot sign.
	if _, err := w.r.Approve(w.f, person("x@iag.test", "Driver"), RequestActionInput{}, nil, reqNow); err == nil {
		t.Fatal("a driver approved at the Accounts Assistant desk")
	} else {
		var sf *StageForbiddenError
		if !errors.As(err, &sf) || !sf.RoleDenied || sf.Perm != "contracts.approve_request_accounts" {
			t.Fatalf("err = %v", err)
		}
	}
	// The role without the desk's permission.
	noPerm := personWith("aa2@iag.test", []string{"contracts.view_requests"}, "Accounts Assistant")
	if _, err := w.r.Approve(w.f, noPerm, RequestActionInput{}, nil, reqNow); err == nil || !strings.Contains(err.Error(), "contracts.approve_request_accounts") {
		t.Fatalf("approve without the permission: %v", err)
	}
	// An Accounts Assistant cannot sign the CSOO desk once it is theirs to wait on.
	w.approve(aa)
	if _, err := w.r.Approve(w.f, person("aa3@iag.test", "Accounts Assistant"), RequestActionInput{}, w.steps, reqNow); err == nil {
		t.Fatal("an Accounts Assistant signed the CSOO desk")
	}
	// A Chief Financial Officer holds the CFO desk, not Finance.
	if d := w.f.Chain.Desks[4]; d.HeldByName("Chief Finance Officer") || d.HeldByName("finance") {
		t.Error("the CFO or a bare 'finance' group holds the payment desk")
	}
	if d := w.f.Chain.Desks[2]; !d.HeldByName("Chief Finance Officer") || !d.HeldByName("finance-cfo") {
		t.Error("the CFO desk does not match the CFO")
	}
	if d := w.f.Chain.Desks[1]; !d.HeldByName("Chief Operating Officer") || !d.HeldByName("COO") || d.HeldByName("CFO") {
		t.Error("the CSOO desk patterns drifted from the monolith's")
	}
}

func TestSeniorApprovalSkipsTheDesksBeforeIt(t *testing.T) {
	// A CFO signing while the request still waits on Accounts Assistant.
	w := newWalker(t, ReqCatGeneral, 1000)
	st := w.approve(cfo)
	w.mustStatus("CFO Approved")
	if w.r.SkippedSteps != "Accounts Assistant, CSOO" || w.r.SkippedBy == nil || *w.r.SkippedBy != "cfo@iag.test" ||
		w.r.SkippedByStep == nil || *w.r.SkippedByStep != "CFO" || w.r.SkippedAt == nil {
		t.Errorf("skip stamps %+v", w.r)
	}
	if st.Skipped != "Accounts Assistant, CSOO" || st.Desk != "cfo" || !st.Standing {
		t.Errorf("step %+v", st)
	}
	if w.r.ApprovedByCFO == nil || w.r.ApprovedByAccounts != nil || w.r.ApprovedByCSOO != nil {
		t.Errorf("only the CFO's own stamp is written: %+v", w.r)
	}

	// A CEO signing at Submitted skips Accounts Assistant, CSOO and CFO.
	w = newWalker(t, ReqCatGeneral, 1000)
	w.approve(ceo)
	w.mustStatus("CEO Approved")
	if w.r.SkippedSteps != "Accounts Assistant, CSOO, CFO" {
		t.Errorf("CEO skip = %q", w.r.SkippedSteps)
	}

	// A CSOO signing on Accounts Assistant's desk skips just that.
	w = newWalker(t, ReqCatGeneral, 1000)
	w.approve(csoo)
	w.mustStatus("CSOO Approved")
	if w.r.SkippedSteps != "Accounts Assistant" {
		t.Errorf("CSOO skip = %q", w.r.SkippedSteps)
	}

	// Nobody skips the CEO: the CFO cannot sign a request waiting on the CEO.
	w = newWalker(t, ReqCatGeneral, 1000)
	w.approve(cfo)
	if _, err := w.r.Approve(w.f, person("cfo2@iag.test", "CFO"), RequestActionInput{}, w.steps, reqNow); err == nil {
		t.Fatal("the CEO's desk was skipped by the CFO")
	}
	// Nor does Finance skip anything ahead of the payment desk.
	w = newWalker(t, ReqCatGeneral, 1000)
	if _, err := w.r.Approve(w.f, fin, RequestActionInput{}, nil, reqNow); err == nil {
		t.Fatal("Finance approved a request still waiting on Accounts Assistant")
	}
	// The skip is only offered over desks the chain marks skippable.
	w = newWalker(t, ReqCatGeneral, 1000)
	w.f.Skippable = map[string]bool{"accounts": true}
	if _, err := w.r.Approve(w.f, cfo, RequestActionInput{}, nil, reqNow); err == nil {
		t.Fatal("skipped the CSOO desk although the chain says it cannot be skipped")
	}
	// After a senior skip, the next desk's holder signs as usual.
	w = newWalker(t, ReqCatGeneral, 1000)
	w.approve(cfo)
	w.approve(ceo)
	w.mustStatus("CEO Approved")
	// Skipping never clears the one-approver rule for a desk at or after the gate.
	w = newWalker(t, ReqCatGeneral, 1000)
	both := person("both@iag.test", "CFO", "CEO")
	w.approve(both)
	w.mustStatus("CEO Approved") // the most senior desk they hold
}

func TestSegregationOfDutiesHoldsForEveryone(t *testing.T) {
	// The raiser cannot approve their own request, whatever they hold.
	f := reqFlow(t, ChainRequestGeneral)
	boss := person("alice@iag.test", "Accounts Assistant") // alice raised it
	r, _ := raise(t, f, ReqCatGeneral, 10, true)
	if _, err := r.Approve(f, boss, RequestActionInput{}, nil, reqNow); err == nil || !strings.Contains(err.Error(), "Maker–checker") {
		t.Fatalf("raiser approved: %v", err)
	}
	// Not even as an administrator.
	adminAlice := person("alice@iag.test")
	adminAlice.Admin = true
	if _, err := r.Approve(f, adminAlice, RequestActionInput{}, nil, reqNow); err == nil || !strings.Contains(err.Error(), "Maker–checker") {
		t.Fatalf("admin raiser approved: %v", err)
	}
	if _, err := r.Reject(f, adminAlice, RequestActionInput{Comment: "no"}, nil, reqNow); err == nil {
		t.Fatal("admin raiser rejected their own request")
	}

	// One person, one signature: the same person holding two desks signs one.
	w := newWalker(t, ReqCatGeneral, 10)
	two := person("two@iag.test", "Accounts Assistant", "CSOO")
	w.approve(two)
	if _, err := w.r.Approve(w.f, two, RequestActionInput{}, w.steps, reqNow); err == nil || !strings.Contains(err.Error(), "Segregation of duties") {
		t.Fatalf("signed two desks: %v", err)
	}
	// ... also an administrator.
	w = newWalker(t, ReqCatGeneral, 10)
	w.approve(aa)
	adm := admin
	adm.ID, adm.Email = "aa@iag.test", "aa@iag.test"
	if _, err := w.r.Approve(w.f, adm, RequestActionInput{}, w.steps, reqNow); err == nil || !strings.Contains(err.Error(), "Segregation of duties") {
		t.Fatalf("an admin signed a second desk: %v", err)
	}
	// Finance cannot also be an approver of the same request.
	w = newWalker(t, ReqCatGeneral, 10)
	w.approve(aa)
	w.approve(csoo)
	w.approve(cfo)
	w.approve(ceo)
	finAA := person("aa@iag.test", "Finance Manager", "Accounts Assistant")
	if _, err := w.r.Pay(w.f, finAA, RequestActionInput{PaymentReference: "x"}, w.steps, reqNow); err == nil {
		t.Fatal("the Accounts Assistant who approved also paid")
	}
	// A legacy row (no step log) is protected by its sign-off columns.
	w = newWalker(t, ReqCatGeneral, 10)
	n := "Aa Name"
	w.r.ApprovedByAccounts = &n
	w.r.Status = "Accounts Assistant Approved"
	same := person("x@iag.test", "CSOO")
	same.DisplayName = "Aa Name"
	w.r.ApprovedByAccounts = ptr("x@iag.test")
	if _, err := w.r.Approve(w.f, same, RequestActionInput{}, nil, reqNow); err == nil {
		t.Fatal("signed a second desk on a copied-in request")
	}
}

func TestAdministratorActsOnAnyDeskAndItIsRecorded(t *testing.T) {
	w := newWalker(t, ReqCatGeneral, 10)
	st := w.approve(admin)
	w.mustStatus("Accounts Assistant Approved")
	if !st.Override || w.r.AdminOverrideBy == nil || *w.r.AdminOverrideBy != "root@iag.test" ||
		w.r.AdminOverrideStep == nil || *w.r.AdminOverrideStep != "Accounts Assistant" ||
		w.r.AdminOverrideAction == nil || *w.r.AdminOverrideAction != "approve" || w.r.AdminOverrideAt == nil {
		t.Errorf("override not recorded: %+v", w.r)
	}
	// An administrator who does hold the desk is not flagged as overriding.
	w = newWalker(t, ReqCatGeneral, 10)
	adm := admin
	adm.Roles = []string{"Accounts Assistant"}
	if st := w.approve(adm); st.Override {
		t.Error("holder flagged as override")
	}
	// An administrator may not pay on top of approving.
	w = newWalker(t, ReqCatGeneral, 0)
	w.approve(admin)
	w.approve(csoo)
	w.approve(cfo)
	w.approve(ceo)
	if _, err := w.r.Pay(w.f, admin, RequestActionInput{}, w.steps, reqNow); err == nil {
		t.Error("the administrator who signed a desk also paid")
	}
}

// ---- reject ----

func TestRejectAtEveryDeskButTheLast(t *testing.T) {
	holders := []GovActor{aa, csoo, cfo, ceo}
	status := []string{"Submitted", "Accounts Assistant Approved", "CSOO Approved", "CFO Approved"}
	for i, h := range holders {
		w := newWalker(t, ReqCatGeneral, 10)
		w.r.Status = status[i]
		if _, err := w.r.Reject(w.f, h, RequestActionInput{}, nil, reqNow); err == nil {
			t.Errorf("desk %d rejected without a reason", i)
		}
		// Not the holder of another desk.
		other := holders[(i+1)%len(holders)]
		if _, err := w.r.Reject(w.f, other, RequestActionInput{Comment: "no"}, nil, reqNow); err == nil {
			t.Errorf("desk %d was rejected by another desk's holder", i)
		}
		st, err := w.r.Reject(w.f, h, RequestActionInput{Comment: "over budget"}, nil, reqNow)
		if err != nil {
			t.Fatalf("desk %d: %v", i, err)
		}
		if w.r.Status != "Rejected" || w.r.RejectedBy == nil || w.r.RejectionReason == nil || *w.r.RejectionReason != "over budget" || st.Action != "reject" {
			t.Errorf("desk %d: %+v", i, w.r)
		}
		// A rejected request cannot be approved or rejected again.
		if _, err := w.r.Approve(w.f, h, RequestActionInput{}, nil, reqNow); err == nil {
			t.Errorf("desk %d: a rejected request was approved", i)
		}
	}
	// After the CEO only Finance confirms payment: no reject, no return.
	w := newWalker(t, ReqCatGeneral, 10)
	w.r.Status = "CEO Approved"
	if _, err := w.r.Reject(w.f, fin, RequestActionInput{Comment: "no"}, nil, reqNow); err == nil {
		t.Error("Finance rejected a CEO-approved request")
	}
	if _, err := w.r.Amend(w.f, fin, RequestActionInput{Comment: "no"}, true, reqNow); err == nil {
		t.Error("Finance returned a CEO-approved request for amendment")
	}
	if _, err := w.r.Amend(w.f, alice, RequestActionInput{Comment: "no"}, true, reqNow); err == nil {
		t.Error("the requester returned a CEO-approved request for amendment")
	}
	if _, err := w.r.Cancel(w.f, alice, RequestActionInput{}, reqNow); err == nil {
		t.Error("the requester cancelled a CEO-approved request")
	}
}

// ---- amend ----

func TestAmendReturnsOneStep(t *testing.T) {
	type tc struct {
		at, wantStatus, returnTo string
		holder                   GovActor
		clears                   string
	}
	cases := []tc{
		{"Submitted", "Returned for Amendment", "Requestor", aa, ""},
		{"Accounts Assistant Approved", "Submitted", "Accounts Assistant", csoo, "accounts"},
		{"CSOO Approved", "Accounts Assistant Approved", "CSOO", cfo, "csoo"},
		{"CFO Approved", "CSOO Approved", "CFO", ceo, "cfo"},
	}
	for _, c := range cases {
		w := newWalker(t, ReqCatGeneral, 10)
		// Stand the request at the desk with its earlier sign-offs.
		now := reqNow
		by := "someone"
		w.r.ApprovedByAccounts, w.r.ApprovedByAccountsAt = &by, &now
		w.r.ApprovedByCSOO, w.r.ApprovedByCSOOAt = &by, &now
		w.r.ApprovedByCFO, w.r.ApprovedByCFOAt = &by, &now
		w.r.Status = c.at
		if _, err := w.r.Amend(w.f, c.holder, RequestActionInput{}, true, reqNow); err == nil {
			t.Errorf("%s: returned without a comment", c.at)
		}
		stranger := person("zed@iag.test", "Driver")
		if _, err := w.r.Amend(w.f, stranger, RequestActionInput{Comment: "fix it"}, true, reqNow); err == nil {
			t.Errorf("%s: a stranger returned the request", c.at)
		}
		st, err := w.r.Amend(w.f, c.holder, RequestActionInput{Comment: "fix the quote"}, true, reqNow)
		if err != nil {
			t.Fatalf("%s: %v", c.at, err)
		}
		if w.r.Status != c.wantStatus || w.r.AmendedReturnTo != c.returnTo || w.r.AmendmentReason != "fix the quote" ||
			w.r.AmendedBy == nil || st.Action != "amend" {
			t.Errorf("%s: status %q returnTo %q reason %q", c.at, w.r.Status, w.r.AmendedReturnTo, w.r.AmendmentReason)
		}
		switch c.clears {
		case "accounts":
			if w.r.ApprovedByAccounts != nil || w.r.ApprovedByCSOO == nil {
				t.Errorf("%s: wrong stamps cleared %+v", c.at, w.r)
			}
		case "csoo":
			if w.r.ApprovedByCSOO != nil || w.r.ApprovedByAccounts == nil {
				t.Errorf("%s: wrong stamps cleared %+v", c.at, w.r)
			}
		case "cfo":
			if w.r.ApprovedByCFO != nil || w.r.ApprovedByCSOO == nil {
				t.Errorf("%s: wrong stamps cleared %+v", c.at, w.r)
			}
		case "":
			if w.r.ApprovedByAccounts != nil || w.r.ApprovedByCSOO != nil || w.r.SubmittedAt != nil {
				t.Errorf("%s: a return to the requester keeps sign-offs %+v", c.at, w.r)
			}
		}
		if len(c.clears) > 0 && !reflect.DeepEqual(st.Undoes, []string{c.clears}) {
			t.Errorf("%s: undoes %v", c.at, st.Undoes)
		}
	}
	// The requester returns their own request from any desk before payment.
	w := newWalker(t, ReqCatGeneral, 10)
	w.approve(aa)
	if _, err := w.r.Amend(w.f, alice, RequestActionInput{Comment: "wrong figure"}, true, reqNow); err != nil {
		t.Fatalf("owner amend: %v", err)
	}
	if w.r.Status != "Submitted" {
		t.Errorf("owner amend status %q", w.r.Status)
	}
	// ... but only with the manage permission.
	w = newWalker(t, ReqCatGeneral, 10)
	if _, err := w.r.Amend(w.f, alice, RequestActionInput{Comment: "x"}, false, reqNow); err == nil {
		t.Error("a requester without the manage permission returned their request")
	}
	// A returned request is resubmitted by its requester only.
	w = newWalker(t, ReqCatGeneral, 10)
	if _, err := w.r.Amend(w.f, aa, RequestActionInput{Comment: "fix"}, true, reqNow); err != nil {
		t.Fatal(err)
	}
	w.mustStatus("Returned for Amendment")
	if _, err := w.r.Submit(w.f, aa, reqNow); err == nil {
		t.Error("someone else resubmitted")
	}
	if _, err := w.r.Submit(w.f, alice, reqNow); err != nil {
		t.Fatalf("resubmit: %v", err)
	}
	w.mustStatus("Submitted")
}

func TestAmountChangesSendTheRequestBack(t *testing.T) {
	// A raised amount at an amendment: back to the first desk, every sign-off cleared.
	w := newWalker(t, ReqCatGeneral, 100)
	w.approve(aa)
	w.approve(csoo)
	w.mustStatus("CSOO Approved")
	if _, err := w.r.Amend(w.f, cfo, RequestActionInput{Comment: "needs more", Amount: ptr(500.0)}, true, reqNow); err != nil {
		t.Fatal(err)
	}
	w.mustStatus("Submitted")
	if w.r.AmountValue() != 500 || w.r.OriginalAmount == nil || *w.r.OriginalAmount != 100 ||
		w.r.ApprovedByAccounts != nil || w.r.ApprovedByCSOO != nil || w.r.SubmittedAt == nil {
		t.Errorf("after a raised amount: %+v", w.r)
	}
	// A lowered amount returns one step only.
	w = newWalker(t, ReqCatGeneral, 100)
	w.approve(aa)
	if _, err := w.r.Amend(w.f, csoo, RequestActionInput{Comment: "less", Amount: ptr(50.0)}, true, reqNow); err != nil {
		t.Fatal(err)
	}
	w.mustStatus("Submitted")
	if w.r.AmountValue() != 50 {
		t.Errorf("amount %v", w.r.AmountValue())
	}
	// Approving with a different amount is not an approval: it goes back, with the reason.
	w = newWalker(t, ReqCatGeneral, 100)
	w.approve(aa)
	if _, err := w.r.Approve(w.f, csoo, RequestActionInput{Amount: ptr(120.0)}, w.steps, reqNow); err == nil {
		t.Fatal("amount changed with no comment")
	}
	st, err := w.r.Approve(w.f, csoo, RequestActionInput{Amount: ptr(120.0), Comment: "typo"}, w.steps, reqNow)
	if err != nil {
		t.Fatal(err)
	}
	if st.Action != "amend" || w.r.Status != "Submitted" || w.r.AmountValue() != 120 {
		t.Errorf("approve with new amount: %+v %q", st, w.r.Status)
	}
	// The payment desk does not take an amount change.
	w = newWalker(t, ReqCatGeneral, 100)
	w.r.Status = "CEO Approved"
	if _, err := w.r.Pay(w.f, fin, RequestActionInput{Amount: ptr(1.0), PaymentReference: "x"}, nil, reqNow); err == nil {
		t.Error("amount changed at payment")
	}
	if _, err := w.r.Amend(w.f, aa, RequestActionInput{Comment: "x", Amount: ptr(-1.0)}, true, reqNow); err == nil {
		t.Error("negative amount accepted")
	}
}

func TestRejectedRequestIsReopenedByItsRequester(t *testing.T) {
	w := newWalker(t, ReqCatGeneral, 10)
	if _, err := w.r.Reject(w.f, aa, RequestActionInput{Comment: "no quote"}, nil, reqNow); err != nil {
		t.Fatal(err)
	}
	if _, err := w.r.Amend(w.f, csoo, RequestActionInput{}, true, reqNow); err == nil {
		t.Error("a stranger reopened a rejected request")
	}
	if _, err := w.r.Amend(w.f, alice, RequestActionInput{}, true, reqNow); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	w.mustStatus("Returned for Amendment")
	if w.r.RejectionReason == nil || *w.r.RejectionReason != "no quote" || w.r.AmendmentReason == "" {
		t.Errorf("the rejection reason is kept for the requester: %+v", w.r)
	}
}

// ---- pay, no amount ----

func TestPaymentAndRequestsWithNoAmount(t *testing.T) {
	// With an amount, the payment must be identified.
	w := newWalker(t, ReqCatPaymentIPC, 900)
	w.r.Status = "CEO Approved"
	if _, err := w.r.Pay(w.f, fin, RequestActionInput{}, nil, reqNow); err == nil {
		t.Fatal("paid without a payment reference")
	}
	// Without one (blank or zero) it settles with no payment.
	for _, amt := range []*float64{nil, ptr(0.0)} {
		w = newWalker(t, ReqCatGeneral, 0)
		w.r.Amount = amt
		w.approve(aa)
		w.approve(csoo)
		w.approve(cfo)
		w.approve(ceo)
		st, err := w.r.Pay(w.f, fin, RequestActionInput{}, w.steps, reqNow)
		if err != nil {
			t.Fatalf("no-amount pay: %v", err)
		}
		if w.r.Status != "Paid" || !w.r.SettledWithoutPayment || w.r.PaymentReference != "" || st.Action != "pay" {
			t.Errorf("no-amount request: %+v", w.r)
		}
	}
	// Only the payment desk's holder pays, and only at that desk.
	w = newWalker(t, ReqCatGeneral, 5)
	if _, err := w.r.Pay(w.f, fin, RequestActionInput{PaymentReference: "x"}, nil, reqNow); err == nil {
		t.Error("paid a request still waiting on Accounts Assistant")
	}
	w.r.Status = "CEO Approved"
	if _, err := w.r.Pay(w.f, csoo, RequestActionInput{PaymentReference: "x"}, nil, reqNow); err == nil {
		t.Error("the CSOO paid")
	}
}

func TestEquipmentHandover(t *testing.T) {
	w := newWalker(t, ReqCatEquipment, 300)
	w.r.Status = "Paid"
	if _, err := w.r.Return(w.f, alice, RequestActionInput{}, reqNow); err == nil {
		t.Error("returned before it was issued")
	}
	if _, err := w.r.Issue(w.f, alice, RequestActionInput{Date: "2026-13-40"}, reqNow); err == nil {
		t.Error("bad date accepted")
	}
	if _, err := w.r.Issue(w.f, alice, RequestActionInput{Date: "2026-12-30"}, reqNow); err != nil {
		t.Fatal(err)
	}
	w.mustStatus("Issued")
	if w.r.IssuedOn != "2026-12-30" || w.r.IssuedBy == nil {
		t.Errorf("issued stamps %+v", w.r)
	}
	if _, err := w.r.Return(w.f, alice, RequestActionInput{}, reqNow); err != nil {
		t.Fatal(err)
	}
	w.mustStatus("Returned")
	if w.r.ReturnedOn != "2026-12-29" {
		t.Errorf("returned on %q", w.r.ReturnedOn)
	}
	// Issued and Returned count as done on the tracker.
	if RequestPosition(w.f.Chain, "Issued").Phase != PhaseDone {
		t.Error("Issued is not done")
	}
	// A general request is never issued.
	g := newWalker(t, ReqCatGeneral, 1)
	g.r.Status = "Paid"
	if _, err := g.r.Issue(g.f, alice, RequestActionInput{}, reqNow); err == nil {
		t.Error("a general request was issued")
	}
}

func TestCancelAndEdit(t *testing.T) {
	f := reqFlow(t, ChainRequestGeneral)
	r, _ := raise(t, f, ReqCatGeneral, 10, false)
	// Draft: the requester edits freely.
	if _, err := r.Edit(f, alice, GovRequestInput{Subject: ptr("Cement"), Department: ptr("Works")}, reqNow); err != nil {
		t.Fatal(err)
	}
	if r.Subject != "Cement" || r.Department != "Works" {
		t.Errorf("edit not applied %+v", r)
	}
	if _, err := r.Edit(f, aa, GovRequestInput{Subject: ptr("x")}, reqNow); err == nil {
		t.Error("someone else edited the draft")
	}
	if _, err := r.Edit(f, alice, GovRequestInput{Subject: ptr(" ")}, reqNow); err == nil {
		t.Error("blank subject accepted")
	}
	if _, err := r.Edit(f, alice, GovRequestInput{Currency: ptr("UGANDA")}, reqNow); err == nil {
		t.Error("bad currency accepted")
	}
	if _, err := r.Edit(f, alice, GovRequestInput{NeededBy: ptr("tomorrow")}, reqNow); err == nil {
		t.Error("bad date accepted")
	}
	// Moving to the equipment category moves the request to the other chain.
	if re, err := r.Edit(f, alice, GovRequestInput{Category: ptr("Equipment / vehicle")}, reqNow); err != nil || !re {
		t.Errorf("rechain = %v, %v", re, err)
	}
	if _, err := r.Edit(f, alice, GovRequestInput{Category: ptr("Leave")}, reqNow); err == nil {
		t.Error("a leave category was accepted")
	}
	// Submitted: locked.
	if _, err := r.Submit(f, alice, reqNow); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Edit(f, alice, GovRequestInput{Subject: ptr("Cement 2")}, reqNow); err == nil {
		t.Error("a submitted request was edited")
	}
	// Cancel: only the raiser (or an admin with a reason), and not once the CEO has approved.
	if _, err := r.Cancel(f, aa, RequestActionInput{}, reqNow); err == nil {
		t.Error("a stranger cancelled")
	}
	if _, err := r.Cancel(f, admin, RequestActionInput{}, reqNow); err == nil {
		t.Error("an admin cancelled someone else's request without a reason")
	}
	c := *r
	if _, err := c.Cancel(f, admin, RequestActionInput{Comment: "duplicate"}, reqNow); err != nil || c.Status != "Cancelled" {
		t.Errorf("admin cancel: %v %q", err, c.Status)
	}
	if _, err := r.Cancel(f, alice, RequestActionInput{}, reqNow); err != nil || r.Status != "Cancelled" {
		t.Fatalf("cancel: %v %q", err, r.Status)
	}
	if _, err := r.Cancel(f, alice, RequestActionInput{}, reqNow); err == nil {
		t.Error("cancelled twice")
	}
	if _, err := r.Submit(f, alice, reqNow); err == nil {
		t.Error("a cancelled request was submitted")
	}
}

func TestActionsForTheCaller(t *testing.T) {
	f := reqFlow(t, ChainRequestGeneral)
	r, _ := raise(t, f, ReqCatGeneral, 10, true)
	a := r.ActionsFor(f, aa, nil, false, reqNow)
	if !a.CanApprove || !a.CanReject || !a.CanAmend || !a.OnYourDesk || a.ActionLabel != "Approve (Accounts Assistant)" {
		t.Errorf("accounts assistant: %+v", a)
	}
	if a.CanPay || a.CanSubmit || a.CanCancel {
		t.Errorf("accounts assistant can do raiser/finance things: %+v", a)
	}
	a = r.ActionsFor(f, cfo, nil, false, reqNow)
	if !a.CanApprove || a.OnYourDesk || a.ActionLabel != "Approve (CFO) · skips Accounts Assistant, CSOO" {
		t.Errorf("cfo (skip-ahead): %+v", a)
	}
	a = r.ActionsFor(f, alice, nil, true, reqNow)
	if a.CanApprove || a.CanReject || !a.CanAmend || !a.CanCancel || a.CanSubmit || a.BlockedReason == "" {
		t.Errorf("the requester: %+v", a)
	}
	a = r.ActionsFor(f, alice, nil, false, reqNow)
	if a.CanCancel || a.CanAmend {
		t.Errorf("the requester without the manage permission: %+v", a)
	}
	d, _ := raise(t, f, ReqCatGeneral, 10, false)
	if a = d.ActionsFor(f, alice, nil, true, reqNow); !a.CanEdit || !a.CanSubmit || a.CanApprove {
		t.Errorf("draft: %+v", a)
	}
	p, _ := raise(t, f, ReqCatGeneral, 10, true)
	p.Status = "CEO Approved"
	if a = p.ActionsFor(f, fin, nil, false, reqNow); !a.CanPay || a.CanApprove || a.CanReject || a.CanAmend || a.ActionLabel != "Make payment" {
		t.Errorf("finance: %+v", a)
	}
}

// ---- chain edits ----

func TestRequestChainDraftsAreChecked(t *testing.T) {
	base := func() chainstore.Definition {
		d := chainstore.FromChain(RequestChainDefaults()[0].Chain)
		for i := range d.Desks {
			d.Desks[i].Skippable = DefaultRequestSkippable()[d.Desks[i].Key]
		}
		return d
	}
	if err := ValidateRequestChainDef(base()); err != nil {
		t.Fatal(err)
	}
	mut := func(name string, edit func(d *chainstore.Definition)) {
		t.Helper()
		d := base()
		edit(&d)
		if err := ValidateRequestChainDef(d); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !errors.Is(err, ErrGovChainInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	mut("terminal renamed", func(d *chainstore.Definition) { d.TerminalLabel = "Settled" })
	mut("value band", func(d *chainstore.Definition) { d.Desks[1].MinValue = 1000 })
	mut("no permission", func(d *chainstore.Definition) { d.Desks[1].RequiredPerm = "" })
	mut("unknown permission", func(d *chainstore.Definition) { d.Desks[1].RequiredPerm = "made.up" })
	mut("same status twice", func(d *chainstore.Definition) { d.Desks[2].StatusLabel = "CSOO Approved" })
	mut("reserved status", func(d *chainstore.Definition) { d.Desks[0].StatusLabel = "Submitted" })
	mut("status named Paid", func(d *chainstore.Definition) { d.Desks[0].StatusLabel = "paid" })
	mut("finance not last", func(d *chainstore.Definition) { d.Desks[3], d.Desks[4] = d.Desks[4], d.Desks[3] })
	mut("finance skippable", func(d *chainstore.Definition) { d.Desks[4].Skippable = true })
	mut("auto approve", func(d *chainstore.Definition) { d.AllowAutoApprove = true })
	mut("one desk", func(d *chainstore.Definition) { d.Desks = d.Desks[4:] })
	// A legitimate edit: a new desk before the CEO, with its own status.
	d := base()
	d.Desks = append(d.Desks[:3:3], append([]chainstore.DeskDef{{
		Key: "legal", Label: "Legal", RolePatterns: []string{`\blegal\b`},
		RequiredPerm: RequestDeskPermission(RequestDeskCEO), StatusLabel: "Legal Cleared"}}, d.Desks[3:]...)...)
	if err := ValidateRequestChainDef(d); err != nil {
		t.Errorf("a new desk was refused: %v", err)
	}
}

func TestEditedChainIsWalkedByItsOwnStatuses(t *testing.T) {
	// A version with a Legal desk before the CEO: positions follow the labels.
	c := RequestChainDefaults()[0].Chain
	desks := append([]approvalchain.Desk{}, c.Desks[:3]...)
	desks = append(desks, approvalchain.Desk{Key: "legal", Label: "Legal", RolePatterns: []string{`legal`},
		RequiredPerm: RequestDeskPermission(RequestDeskCEO), StatusLabel: "Legal Cleared"})
	desks = append(desks, c.Desks[3:]...)
	c.Key = "request.general@2"
	c.Desks = desks
	eng := approvalchain.NewEngine(approvalchain.MustRegistry(c))
	ch, _ := eng.Registry().Get("request.general@2")
	f := RequestFlow{Key: c.Key, Chain: ch, Engine: eng, Skippable: DefaultRequestSkippable()}
	if p := RequestPosition(ch, "CFO Approved"); p.Phase != PhaseDesk || ch.Desks[p.Desk].Key != "legal" {
		t.Fatalf("after the CFO the request waits on %+v", p)
	}
	r, _ := raise(t, f, ReqCatGeneral, 1, true)
	w := &walker{t: t, f: f, r: r}
	w.approve(aa)
	w.approve(csoo)
	w.approve(cfo)
	w.mustStatus("CFO Approved")
	w.approve(person("lex@iag.test", "Legal"))
	w.mustStatus("Legal Cleared")
	w.approve(ceo)
	w.mustStatus("CEO Approved")
}
