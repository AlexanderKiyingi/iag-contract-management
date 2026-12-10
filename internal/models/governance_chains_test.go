package models

import (
	"errors"
	"strings"
	"testing"
)

// ta is a test approver who holds every stage permission. ta("") is an
// unattributed (system) actor.
func ta(name string) GovActor {
	return GovActor{
		ID: name, Email: name, DisplayName: name, Roles: []string{"tester"},
		HasPerm: func(string) bool { return true },
	}
}

// withPerms is an approver holding only the listed permissions.
func withPerms(name string, perms ...string) GovActor {
	a := ta(name)
	a.HasPerm = func(code string) bool {
		for _, p := range perms {
			if p == code {
				return true
			}
		}
		return false
	}
	return a
}

// These cover the seams of running the governance workflows on the shared
// approval engine — the places where reconstructing engine state from the
// stored wire format could quietly change behaviour.

// A human clears a stage, an unattributed actor clears the next, then the same
// human clears the one after: an unattributed stage breaks the succession.
func TestSuccessionLooksOnlyAtTheImmediatelyPreviousStage(t *testing.T) {
	p := NewPayment("P", "M", "C", 1000, 0)
	if _, _, _, err := p.Advance(ta("alice"), "d"); err != nil {
		t.Fatalf("stage 0 by alice: %v", err)
	}
	if _, _, _, err := p.Advance(ta(""), "d"); err != nil {
		t.Fatalf("stage 1 by an unattributed actor: %v", err)
	}
	if _, _, _, err := p.Advance(ta("alice"), "d"); err != nil {
		t.Fatalf("stage 2 by alice: %v — an unattributed stage breaks the succession", err)
	}
}

func TestSuccessionBlocksTheImmediatelyPreviousApprover(t *testing.T) {
	p := NewPayment("P", "M", "C", 1000, 0)
	if _, _, _, err := p.Advance(ta("alice"), "d"); err != nil {
		t.Fatalf("stage 0: %v", err)
	}
	if _, _, _, err := p.Advance(ta("alice"), "d"); !errors.Is(err, ErrSelfSuccession) {
		t.Fatalf("stage 1 by alice again: %v, want ErrSelfSuccession", err)
	}
}

func TestVariationRaiserCannotClearTheSecondStage(t *testing.T) {
	v := NewVariation("V", "C", "VO-1", "T", 100, 0, "", "", "", ta("alice"), "d")
	if _, err := v.Advance(ta("alice"), "d"); !errors.Is(err, ErrSelfSuccession) {
		t.Fatalf("raiser advancing their own variation: %v, want ErrSelfSuccession", err)
	}
	if _, err := v.Advance(ta("bob"), "d"); err != nil {
		t.Fatalf("a different approver: %v", err)
	}
}

// The built-in matrix is the migration-026 seed: today's stage labels as desk
// keys, a permission per stage, any-role patterns, segregation on.
func TestBuiltinMatrixMatchesTheSeedStages(t *testing.T) {
	ResetGovernanceChains()
	want := map[string][]string{
		ChainGovPayment:     {"PM Approval", "Finance Review", "Payment Authorization", "Paid"},
		ChainGovVariation:   {"Project Manager", "Department Head", "Procurement", "Management"},
		ChainGovRequisition: {"Project Manager", "Department Head", "Finance", "Management"},
	}
	for key, stages := range want {
		chain, ok := GovernanceChain(key)
		if !ok {
			t.Fatalf("chain %q is not installed", key)
		}
		if got := chain.DeskKeys(); strings.Join(got, "|") != strings.Join(stages, "|") {
			t.Errorf("chain %q desks = %v, want %v", key, got, stages)
		}
		for _, d := range chain.Desks {
			if d.Label != d.Desk {
				t.Errorf("chain %q desk %q label %q: labels are the stage names", key, d.Desk, d.Label)
			}
			if d.RequiredPerm != StagePermission(key, d.Desk) || !strings.HasPrefix(d.RequiredPerm, "contracts.approve_") {
				t.Errorf("chain %q desk %q requiredPerm = %q", key, d.Desk, d.RequiredPerm)
			}
			if len(d.RolePatterns) != 1 || d.RolePatterns[0] != AnyRolePattern || !d.AllowRequester {
				t.Errorf("chain %q desk %q: patterns %v allowRequester %v", key, d.Desk, d.RolePatterns, d.AllowRequester)
			}
		}
		if !chain.NoSuccessiveApprover {
			t.Errorf("chain %q does not enforce segregation of duties", key)
		}
	}
	if p := StagePermission(ChainGovPayment, "Payment Authorization"); p != "contracts.approve_payment_payment_authorization" {
		t.Errorf("StagePermission = %q", p)
	}
}

// Every stage permission is registered with auth and kept by custom roles.
func TestStagePermissionsAreCatalogued(t *testing.T) {
	registered := map[string]bool{}
	for _, d := range PermissionDescriptors() {
		registered[d.Name] = true
	}
	for _, c := range DefaultGovernanceChains() {
		for _, d := range c.Desks {
			if !registered[d.RequiredPerm] {
				t.Errorf("%s is not registered with auth", d.RequiredPerm)
			}
		}
	}
	if !registered[PermManageApprovalChains] {
		t.Errorf("%s is not registered", PermManageApprovalChains)
	}
	kept := NormalizePermissions([]string{"contracts.approve_payment_paid"})
	if len(kept) != 1 || kept[0] != "contracts.approve_payment_paid" {
		t.Errorf("custom roles drop stage permissions: %v", kept)
	}
}

func TestGovStateTracksTheStoredStage(t *testing.T) {
	ResetGovernanceChains()
	m := currentGovMatrix.Load()
	chain := m.chains[ChainGovPayment]
	steps := make([]stepRecord, len(chain.Desks))
	for i, d := range chain.Desks {
		steps[i] = stepRecord{Step: d.Desk}
	}
	for stage := range chain.Desks {
		s := govState(m, ChainGovPayment, stage, steps)
		if got := s.StageIndex; got != stage {
			t.Errorf("stage %d: stageIndex = %d", stage, got)
		}
		if string(s.Desk) != chain.Desks[stage].Desk {
			t.Errorf("stage %d: desk = %q", stage, s.Desk)
		}
	}
	if _, _, _, err := govAdvance(m, ChainGovPayment, len(chain.Desks), steps, nil, ta("alice")); !errors.Is(err, ErrWorkflowComplete) {
		t.Errorf("advancing past the last stage: %v, want ErrWorkflowComplete", err)
	}
}

// ---------------- actor construction ----------------

func TestGovActorFromSession(t *testing.T) {
	sess := Session{
		Email: "Alice@iag.test", DisplayName: "Alice Smith", UserID: "u-1", Role: "manager",
		Groups:      []string{"finance", "Manager"},
		Permissions: []string{"contracts.approve_payment_finance_review"},
	}
	a := GovActorFromSession(sess)
	if a.ID != "Alice@iag.test" || a.StoredName() != "Alice Smith" || a.Admin {
		t.Fatalf("actor = %+v", a)
	}
	// Groups first, coarse role appended, de-duplicated case-insensitively.
	if strings.Join(a.Roles, ",") != "finance,Manager" {
		t.Errorf("roles = %v", a.Roles)
	}
	if !a.HasPerm("contracts.approve_payment_finance_review") || a.HasPerm("contracts.approve_payment_paid") {
		t.Error("HasPerm does not follow the session's permissions")
	}
	for _, s := range []string{"alice@iag.test", "ALICE SMITH", "u-1"} {
		if !a.Matches(s) {
			t.Errorf("actor should match %q", s)
		}
	}

	noEmail := GovActorFromSession(Session{UserID: "u-2", Role: "viewer"})
	if noEmail.ID != "u-2" || noEmail.StoredName() != "u-2" || strings.Join(noEmail.Roles, ",") != "viewer" {
		t.Errorf("no-email actor = %+v", noEmail)
	}
	if !GovActorFromSession(Session{}).Anonymous() {
		t.Error("an empty session must be anonymous")
	}
	for _, role := range []string{"admin", "super_admin"} {
		ad := GovActorFromSession(Session{Email: "x@y", Role: role})
		if !ad.Admin || !ad.HasPerm("contracts.approve_requisition_finance") {
			t.Errorf("%s should be an admin holding every permission", role)
		}
	}
}

// ---------------- per-stage permissions ----------------

func TestStagePermissionIsRequired(t *testing.T) {
	ResetGovernanceChains()
	p := NewPayment("P", "M", "C", 1000, 0)
	_, _, _, err := p.Advance(withPerms("bob", "payments.update"), "d")
	var sf *StageForbiddenError
	if !errors.As(err, &sf) || !errors.Is(err, ErrForbidden) {
		t.Fatalf("advance without the stage permission: %v, want StageForbiddenError", err)
	}
	if !strings.Contains(sf.Error(), "contracts.approve_payment_pm_approval") || !strings.Contains(sf.Error(), "PM Approval") {
		t.Errorf("message should name the stage and permission: %q", sf.Error())
	}
	if p.Stage != 0 || p.History[0].By != "" {
		t.Fatal("a refused advance must not change the payment")
	}
	// The permission for a different stage does not help.
	if _, _, _, err := p.Advance(withPerms("bob", "contracts.approve_payment_finance_review"), "d"); !errors.As(err, &sf) {
		t.Fatalf("another stage's permission: %v", err)
	}
	if _, _, _, err := p.Advance(withPerms("bob", "contracts.approve_payment_pm_approval"), "d"); err != nil {
		t.Fatalf("holder of the stage permission: %v", err)
	}
	if p.History[0].By != "bob" || p.History[0].ByID != "bob" {
		t.Errorf("history[0] = %+v", p.History[0])
	}
}

func TestRejectRequiresTheStagePermission(t *testing.T) {
	ResetGovernanceChains()
	v := NewVariation("V", "C", "VO-1", "T", 1, 0, "", "", "", ta("alice"), "d")
	var sf *StageForbiddenError
	if err := v.Reject(withPerms("bob"), "d", "no"); !errors.As(err, &sf) || sf.Stage != "Department Head" {
		t.Fatalf("reject without permission: %v", err)
	}
	if v.Status != "Pending" {
		t.Fatal("a refused reject must not change the variation")
	}
	if err := v.Reject(withPerms("bob", "contracts.approve_variation_department_head"), "d", "no"); err != nil {
		t.Fatalf("reject with permission: %v", err)
	}
	if v.Status != "Rejected" || v.Approvals[1].Note != "no" || v.Approvals[1].ByID != "bob" {
		t.Fatalf("after reject: %+v", v)
	}
	if err := v.Reject(ta("carol"), "d", "again"); !errors.Is(err, ErrWorkflowComplete) {
		t.Fatalf("rejecting a rejected variation: %v", err)
	}
}

func TestAdminBypassesPermissionsButNotSegregation(t *testing.T) {
	ResetGovernanceChains()
	admin := GovActorFromSession(Session{Email: "root@iag.test", DisplayName: "Root", Role: "admin"})
	p := NewPayment("P", "M", "C", 1000, 0)
	if _, _, _, err := p.Advance(admin, "d"); err != nil {
		t.Fatalf("admin stage 0: %v", err)
	}
	if _, _, _, err := p.Advance(admin, "d"); !errors.Is(err, ErrSelfSuccession) {
		t.Fatalf("admin signing two stages in a row: %v, want ErrSelfSuccession", err)
	}
}

// ---------------- identity against legacy records ----------------

// Records signed before byId existed hold only the display name. The person
// behind it must still be blocked from the next stage, under any of their
// names.
func TestSuccessionAgainstLegacyDisplayNameRecord(t *testing.T) {
	ResetGovernanceChains()
	v := NewVariation("V", "C", "VO-1", "T", 1, 0, "", "", "", ta("x"), "d")
	// Legacy: stage 1 signed as "Alice Smith", no byId.
	v.Approvals[0] = VariationApproval{Step: "Project Manager", By: "Raiser"}
	v.Approvals[1] = VariationApproval{Step: "Department Head", By: "Alice Smith"}
	v.Stage = 2
	alice := GovActorFromSession(Session{Email: "alice@iag.test", DisplayName: "Alice Smith", Role: "manager",
		Permissions: []string{"contracts.approve_variation_procurement"}})
	if _, err := v.Advance(alice, "d"); !errors.Is(err, ErrSelfSuccession) {
		t.Fatalf("legacy display-name signer advancing the next stage: %v, want ErrSelfSuccession", err)
	}
	// Legacy record holding the email instead.
	v.Approvals[1].By = "alice@iag.test"
	if _, err := v.Advance(alice, "d"); !errors.Is(err, ErrSelfSuccession) {
		t.Fatalf("legacy email signer: %v, want ErrSelfSuccession", err)
	}
	bob := GovActorFromSession(Session{Email: "bob@iag.test", DisplayName: "Bob", Role: "manager",
		Permissions: []string{"contracts.approve_variation_procurement"}})
	if _, err := v.Advance(bob, "d"); err != nil {
		t.Fatalf("a different person: %v", err)
	}
	if v.Approvals[2].By != "Bob" || v.Approvals[2].ByID != "bob@iag.test" {
		t.Errorf("stored step = %+v, want display name + identity", v.Approvals[2])
	}
}

// New records compare on byId: a different person who happens to share the
// previous signer's display name is not blocked, and a renamed signer is.
func TestSuccessionComparesOnIdentityWhenRecorded(t *testing.T) {
	ResetGovernanceChains()
	p := NewPayment("P", "M", "C", 1000, 0)
	alice := GovActorFromSession(Session{Email: "alice@iag.test", DisplayName: "A. Smith", Role: "manager",
		Permissions: []string{"contracts.approve_payment_pm_approval", "contracts.approve_payment_finance_review"}})
	if _, _, _, err := p.Advance(alice, "d"); err != nil {
		t.Fatal(err)
	}
	renamed := alice
	renamed.DisplayName = "Alice Smith-Jones"
	if _, _, _, err := p.Advance(renamed, "d"); !errors.Is(err, ErrSelfSuccession) {
		t.Fatalf("same identity, new display name: %v", err)
	}
	namesake := GovActorFromSession(Session{Email: "asmith2@iag.test", DisplayName: "A. Smith", Role: "manager",
		Permissions: []string{"contracts.approve_payment_finance_review"}})
	if _, _, _, err := p.Advance(namesake, "d"); err != nil {
		t.Fatalf("different identity sharing a display name: %v", err)
	}
}

// ---------------- matrix validation and swapping ----------------

func TestValidateGovChain(t *testing.T) {
	base := func() GovApprovalChain {
		c, _ := GovernanceChain(ChainGovRequisition)
		return c
	}
	ResetGovernanceChains()
	cases := map[string]func(*GovApprovalChain){
		"unknown chain":      func(c *GovApprovalChain) { c.ChainKey = "gov.other" },
		"missing permission": func(c *GovApprovalChain) { c.Desks[1].RequiredPerm = "" },
		"unknown permission": func(c *GovApprovalChain) { c.Desks[1].RequiredPerm = "contracts.approve_nothing" },
		"bad role pattern":   func(c *GovApprovalChain) { c.Desks[1].RolePatterns = []string{"("} },
		"duplicate desk":     func(c *GovApprovalChain) { c.Desks[2].Desk = c.Desks[1].Desk },
		"value band":         func(c *GovApprovalChain) { c.Desks[1].MinValue = 5 },
		"terminal changed":   func(c *GovApprovalChain) { c.TerminalLabel = "Done" },
		"too few desks":      func(c *GovApprovalChain) { c.Desks = c.Desks[:1] },
		"blank desk key":     func(c *GovApprovalChain) { c.Desks[3].Desk = "" },
	}
	for name, mut := range cases {
		c := base()
		mut(&c)
		if err := ValidateGovChain(NormalizeGovChain(c)); !errors.Is(err, ErrGovChainInvalid) {
			t.Errorf("%s: %v, want ErrGovChainInvalid", name, err)
		}
	}
	pay, _ := GovernanceChain(ChainGovPayment)
	pay.Desks = pay.Desks[:2]
	if err := ValidateGovChain(pay); err == nil || !strings.Contains(err.Error(), PaymentAuthorizationDesk) {
		t.Errorf("payment chain without its authorization desk: %v", err)
	}
	if err := ValidateGovChain(base()); err != nil {
		t.Errorf("the seed chain is invalid: %v", err)
	}
}

func TestInstallSwapsAndRefusesIncompleteMatrix(t *testing.T) {
	defer ResetGovernanceChains()
	chains := DefaultGovernanceChains()
	if err := InstallGovernanceChains(chains[:2]); !errors.Is(err, ErrGovChainInvalid) {
		t.Fatalf("installing a matrix missing a chain: %v", err)
	}
	// Tighten the requisition Finance desk to a finance group.
	for i := range chains[2].Desks {
		if chains[2].Desks[i].Desk == "Finance" {
			chains[2].Desks[i].RolePatterns = []string{"^finance$"}
		}
	}
	if err := InstallGovernanceChains(chains); err != nil {
		t.Fatal(err)
	}
	rq := NewRequisition("R", "N", "T", 1, ta("alice"), "d")
	if _, err := rq.Advance(ta("bob"), "d"); err != nil {
		t.Fatal(err)
	}
	var sf *StageForbiddenError
	if _, err := rq.Advance(ta("carol"), "d"); !errors.As(err, &sf) || !sf.RoleDenied {
		t.Fatalf("a non-finance group at the tightened desk: %v", err)
	}
	fin := ta("carol")
	fin.Roles = []string{"Finance"}
	if _, err := rq.Advance(fin, "d"); err != nil {
		t.Fatalf("finance group: %v", err)
	}
}

func TestAllowRequesterOffRefusesTheRaiser(t *testing.T) {
	defer ResetGovernanceChains()
	chains := DefaultGovernanceChains()
	chains[1].Desks[2].AllowRequester = false // variation Procurement
	chains[1].NoSuccessiveApprover = false
	if err := InstallGovernanceChains(chains); err != nil {
		t.Fatal(err)
	}
	v := NewVariation("V", "C", "VO-1", "T", 1, 0, "", "", "", ta("alice"), "d")
	if _, err := v.Advance(ta("bob"), "d"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Advance(ta("alice"), "d"); !errors.Is(err, ErrSelfApproval) {
		t.Fatalf("raiser at a desk that refuses requesters: %v, want ErrSelfApproval", err)
	}
	if _, err := v.Advance(ta("bob"), "d"); err != nil {
		t.Fatalf("with segregation off the previous signer may continue: %v", err)
	}
}
