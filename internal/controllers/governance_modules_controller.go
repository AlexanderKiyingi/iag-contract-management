package controllers

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// ---------------- Requisitions ----------------

func (g *GovernanceController) ListRequisitions(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.read") {
		return
	}
	list, err := g.gov.ListRequisitions(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) GetRequisition(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.read") {
		return
	}
	rq, err := g.gov.GetRequisition(r.Context(), pathSegmentAfter(r, "requisitions"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, rq)
}

func (g *GovernanceController) CreateRequisition(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.create") {
		return
	}
	var in models.RequisitionInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		views.Error(w, http.StatusBadRequest, "title is required")
		return
	}
	// Requisition number is auto-generated when left blank.
	no := strings.TrimSpace(in.No)
	if no == "" {
		gen, err := g.gov.NextRequisitionNo(r.Context())
		if err != nil {
			views.WriteError(w, err)
			return
		}
		no = gen
	}
	g.gov.RefreshChains(r.Context())
	rq := models.NewRequisition(models.NewGovID("GREQ"), no, strings.TrimSpace(in.Title), in.Estimate, g.raiser(r), nowStamp())
	rq.Department, rq.Requester, rq.Type = in.Department, in.Requester, in.Type
	rq.ProcurementMethod, rq.Supplier, rq.BudgetCode = in.ProcurementMethod, in.Supplier, in.BudgetCode
	rq.Urgency, rq.Justification = in.Urgency, in.Justification
	rq.PMProjectID = strings.TrimSpace(in.PMProjectID)
	if in.Docs != nil {
		rq.Docs = in.Docs
	}
	if rq.Urgency == "" {
		rq.Urgency = "Medium"
	}
	if g.refuseClosedBudget(w, r, rq.BudgetCode) {
		return
	}
	created, err := g.gov.CreateRequisition(r.Context(), rq)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.notifyRequisition(r.Context(), *created)
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) AdvanceRequisition(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.update") {
		return
	}
	rq, err := g.gov.GetRequisition(r.Context(), pathSegmentAfter(r, "requisitions"))
	if g.handleErr(w, err) {
		return
	}
	var in models.WorkflowActionInput
	_ = decodeJSON(r, &in)
	who, ok := g.approver(w, r, in.By)
	if !ok {
		return
	}
	fromStage, fromStatus := rq.Stage, rq.Status
	approved, aerr := rq.Advance(who, nowStamp())
	if writeStageErr(w, aerr, "requisition is not pending approval") {
		return
	}
	// The last approval and its message to procurement are saved together: an
	// approval whose message was lost would wait on procurement for ever.
	var updated *models.GovRequisition
	err = g.gov.InTx(r.Context(), func(ctx context.Context) error {
		var terr error
		if updated, terr = g.gov.UpdateRequisition(ctx, *rq, fromStage, fromStatus); terr != nil {
			return terr
		}
		if !approved || g.events == nil {
			return nil
		}
		// Procurement consumes this and re-approves the requisition against
		// the department budget; its decision comes back as
		// procurement.governance_requisition.* (internal/consumer).
		if terr = g.events.PublishCommercialTx(ctx, "contracts.requisition.approved", map[string]any{
			"requisitionId": updated.ID, "no": updated.No, "title": updated.Title,
			"estimate": updated.Estimate, "supplier": updated.Supplier,
			"procurementMethod": updated.ProcurementMethod, "budgetCode": updated.BudgetCode,
			"department": updated.Department, "requester": updated.Requester,
			"pmProjectId": updated.PMProjectID,
		}, updated.No); terr != nil {
			return terr
		}
		if g.events.Enabled() {
			marked, merr := g.gov.MarkRequisitionAwaitingProcurement(ctx, updated.ID)
			if merr != nil {
				return merr
			}
			updated = marked
		}
		return nil
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	if approved {
		g.notifyGovDecision(r.Context(), "Request "+strings.TrimSpace(updated.No), updated.ID, "approved", updated.Requester, nil)
	} else {
		g.notifyRequisition(r.Context(), *updated)
	}
	views.JSON(w, http.StatusOK, updated)
}

// PatchRequisition corrects a requisition's own description. See PatchVariation
// for why status, stage, approvals and linkedContract are not reachable here.
func (g *GovernanceController) PatchRequisition(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.update") {
		return
	}
	req, err := g.gov.GetRequisition(r.Context(), pathSegmentAfter(r, "requisitions"))
	if g.handleErr(w, err) {
		return
	}
	// A requisition opens as "Pending Approval" (NewRequisition), not
	// "Pending" — the variation chain's word. Guarding on the wrong one made
	// every raised requisition uneditable from the moment it was raised, which
	// is the opposite of what this handler exists for.
	if req.Status != "Pending Approval" {
		views.Error(w, http.StatusConflict, "this requisition is "+strings.ToLower(req.Status)+" and can no longer be edited")
		return
	}
	var p models.GovRequisitionPatch
	if err := decodeJSON(r, &p); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// The estimate is what the approval bands are resolved against, so it is
	// frozen once anyone beyond the raiser has signed.
	if req.Stage > 1 && p.Estimate != nil && *p.Estimate != req.Estimate {
		views.Error(w, http.StatusConflict,
			"estimate is fixed once an approver has signed — reject and raise a new requisition")
		return
	}
	if p.No != nil {
		if strings.TrimSpace(*p.No) == "" {
			views.Error(w, http.StatusBadRequest, "no is required")
			return
		}
		req.No = strings.TrimSpace(*p.No)
	}
	if p.Title != nil {
		if strings.TrimSpace(*p.Title) == "" {
			views.Error(w, http.StatusBadRequest, "title is required")
			return
		}
		req.Title = strings.TrimSpace(*p.Title)
	}
	if p.Department != nil {
		req.Department = *p.Department
	}
	if p.Requester != nil {
		req.Requester = *p.Requester
	}
	if p.Type != nil {
		req.Type = *p.Type
	}
	if p.ProcurementMethod != nil {
		req.ProcurementMethod = *p.ProcurementMethod
	}
	if p.Supplier != nil {
		req.Supplier = *p.Supplier
	}
	if p.Estimate != nil {
		req.Estimate = *p.Estimate
	}
	if p.BudgetCode != nil && strings.TrimSpace(*p.BudgetCode) != strings.TrimSpace(req.BudgetCode) {
		if g.refuseClosedBudget(w, r, *p.BudgetCode) {
			return
		}
		req.BudgetCode = *p.BudgetCode
	}
	if p.Urgency != nil {
		req.Urgency = *p.Urgency
	}
	if p.Justification != nil {
		req.Justification = *p.Justification
	}
	if p.PMProjectID != nil {
		req.PMProjectID = *p.PMProjectID
	}
	updated, err := g.gov.UpdateRequisitionDetails(r.Context(), *req)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) RejectRequisition(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.update") {
		return
	}
	rq, err := g.gov.GetRequisition(r.Context(), pathSegmentAfter(r, "requisitions"))
	if g.handleErr(w, err) {
		return
	}
	var in models.WorkflowActionInput
	_ = decodeJSON(r, &in)
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		views.Error(w, http.StatusBadRequest, "a reason is required to reject a requisition")
		return
	}
	who, ok := g.approver(w, r, in.By)
	if !ok {
		return
	}
	fromStage, fromStatus := rq.Stage, rq.Status
	if writeStageErr(w, rq.Reject(who, nowStamp(), reason), "requisition is not pending approval") {
		return
	}
	updated, err := g.gov.UpdateRequisition(r.Context(), *rq, fromStage, fromStatus)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.notifyGovDecision(r.Context(), "Request "+strings.TrimSpace(updated.No),
		updated.ID, "rejected", updated.Requester, nil)
	views.JSON(w, http.StatusOK, updated)
}

// ConvertRequisition turns an approved requisition into a draft governance
// contract and links them.
func (g *GovernanceController) ConvertRequisition(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "requisitions.update") {
		return
	}
	rq, err := g.gov.GetRequisition(r.Context(), pathSegmentAfter(r, "requisitions"))
	if g.handleErr(w, err) {
		return
	}
	if rq.Status != "Approved" {
		views.Error(w, http.StatusUnprocessableEntity, "only an approved requisition can be converted")
		return
	}
	if rq.LinkedContract != nil && *rq.LinkedContract != "" {
		views.Error(w, http.StatusConflict, "requisition already converted")
		return
	}
	// Procurement re-approves every governance requisition against the
	// department budget; no contract until it has. Requisitions approved before
	// this hand-off existed carry no procurement status and are not held.
	if requireProcurementApproval() {
		switch rq.ProcurementStatus {
		case models.ProcurementAwaiting:
			views.Error(w, http.StatusConflict, "requisition is awaiting procurement approval")
			return
		case models.ProcurementRejected:
			views.Error(w, http.StatusConflict, "requisition was rejected by procurement")
			return
		}
	}
	contract := models.GovContract{
		ID: models.NewGovID("GCT"), Number: rq.No, Name: rq.Title, Contractor: rq.Supplier,
		Type: rq.Type, Department: rq.Department, Value: rq.Estimate, Status: models.GovDraft,
		PMProjectID: rq.PMProjectID, // inherit the requisition's parent PM project
		Documents:   rq.Docs,
		Activity:    []models.GovActivity{{Date: nowStamp(), Actor: g.actor(r), ByID: g.raiser(r).ID, Action: "Created from requisition " + rq.No}},
	}
	// Claim the request before creating the contract, in one transaction: two
	// clicks at once then make one contract, and the second is told so.
	rq.LinkedContract = &contract.ID
	rq.Status = "Converted"
	partyID := g.contractorPartyID(r.Context(), contract.ContractorID)
	var created *models.GovContract
	err = g.gov.InTx(r.Context(), func(ctx context.Context) error {
		if _, uerr := g.gov.UpdateRequisition(ctx, *rq, rq.Stage, "Approved"); uerr != nil {
			return uerr
		}
		c, cerr := g.gov.CreateContract(ctx, contract)
		if cerr != nil {
			return cerr
		}
		created = c
		if g.events == nil {
			return nil
		}
		return g.events.PublishCommercialTx(ctx, "contracts.requisition.converted", map[string]any{
			"requisitionId": rq.ID, "no": rq.No, "contractId": created.ID, "contractNumber": created.Number,
			"contractor": created.Contractor, "value": created.Value, "currency": contractCurrency(created.Currency),
			"pmProjectId": created.PMProjectID,
			"partyId":     partyID,
		}, rq.No)
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.publishPMProjectLink(r, *created, events.TypeContractCreated, "")
	g.syncContract(r.Context(), created.ID)
	if g.chat != nil {
		go g.ensureContractThread(g.model.SessionFromRequest(r.Context()).UserID, *created)
	}
	views.JSON(w, http.StatusCreated, created)
}

// ---------------- Obligations ----------------

func (g *GovernanceController) ListObligations(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "obligations.read") {
		return
	}
	list, err := g.gov.ListObligations(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// ListContractObligations returns the obligations for a single contract.
func (g *GovernanceController) ListContractObligations(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "obligations.read") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	list, err := g.gov.ListObligationsByContract(r.Context(), c.ID)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) CreateObligation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "obligations.create") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	var in models.ObligationInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Type) == "" {
		views.Error(w, http.StatusBadRequest, "type is required")
		return
	}
	// Normalize onto the canonical set so legacy/free-form inputs ("Compliant",
	// "Due Soon", "Pending") are stored consistently and match the KPI filters.
	status := models.NormalizeObligationStatus(in.Status)
	o := models.GovObligation{
		ID: models.NewGovID("GOB"), ContractID: c.ID, Type: in.Type, Owner: in.Owner, DueDate: in.DueDate,
		Frequency: defStr(in.Frequency, "Once"), Evidence: in.Evidence, Status: status, Escalation: in.Escalation,
	}
	created, err := g.gov.CreateObligation(r.Context(), o)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) PatchObligation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "obligations.update") {
		return
	}
	o, err := g.gov.GetObligation(r.Context(), lastPathSegment(r))
	if g.handleErr(w, err) {
		return
	}
	var in models.ObligationPatch
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// Moving an obligation to another contract is allowed, but only to one that
	// exists — a bad id here would orphan the row where nothing lists it.
	if in.ContractID != nil && strings.TrimSpace(*in.ContractID) != o.ContractID {
		target := strings.TrimSpace(*in.ContractID)
		if target == "" {
			views.Error(w, http.StatusBadRequest, "contractId cannot be cleared")
			return
		}
		if _, err := g.gov.GetContract(r.Context(), target); err != nil {
			views.Error(w, http.StatusBadRequest, "contractId does not name a contract")
			return
		}
		o.ContractID = target
	}
	if in.Type != nil {
		if strings.TrimSpace(*in.Type) == "" {
			views.Error(w, http.StatusBadRequest, "type is required")
			return
		}
		o.Type = *in.Type
	}
	if in.Owner != nil {
		o.Owner = *in.Owner
	}
	if in.DueDate != nil {
		o.DueDate = *in.DueDate
	}
	if in.Frequency != nil {
		o.Frequency = *in.Frequency
	}
	if in.Evidence != nil {
		o.Evidence = *in.Evidence
	}
	if in.Status != nil {
		o.Status = models.NormalizeObligationStatus(*in.Status)
	}
	if in.Escalation != nil {
		o.Escalation = *in.Escalation
	}
	updated, err := g.gov.UpdateObligation(r.Context(), *o)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) DeleteObligation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "obligations.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteObligation(r.Context(), lastPathSegment(r))) {
		return
	}
	views.NoContent(w)
}

// ---------------- Approval rules ----------------

func (g *GovernanceController) ListApprovalRules(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "approvals.read") {
		return
	}
	list, err := g.gov.ListApprovalRules(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) ResolveApprovalRoute(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "approvals.read") {
		return
	}
	value, _ := strconv.ParseInt(r.URL.Query().Get("value"), 10, 64)
	rules, err := g.gov.ListApprovalRules(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	rule := models.ResolveApprovalRoute(rules, value)
	if rule == nil {
		views.JSON(w, http.StatusOK, map[string]any{"value": value, "rule": nil, "route": []string{}})
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"value": value, "rule": rule, "route": rule.Route})
}

func (g *GovernanceController) UpsertApprovalRule(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "approvals.update") {
		return
	}
	var in models.ApprovalRuleInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		views.Error(w, http.StatusBadRequest, "name is required")
		return
	}
	id := in.ID
	if id == "" {
		id = models.NewGovID("GAR")
	}
	rule := models.GovApprovalRule{
		ID: id, Name: in.Name, Applies: in.Applies, Threshold: in.Threshold,
		MinValue: in.MinValue, MaxValue: in.MaxValue, Route: in.Route, Status: defStr(in.Status, "Active"),
	}
	if rule.Route == nil {
		rule.Route = []string{}
	}
	out, err := g.gov.UpsertApprovalRule(r.Context(), rule)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, out)
}

func (g *GovernanceController) DeleteApprovalRule(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "approvals.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteApprovalRule(r.Context(), lastPathSegment(r))) {
		return
	}
	views.NoContent(w)
}

// ---------------- Templates ----------------

func (g *GovernanceController) ListTemplates(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "templates.read") {
		return
	}
	list, err := g.gov.ListTemplates(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) UpsertTemplate(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "templates.update") {
		return
	}
	var in models.TemplateInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		views.Error(w, http.StatusBadRequest, "name is required")
		return
	}
	id := in.ID
	if id == "" {
		id = models.NewGovID("GTPL")
	}
	t := models.GovTemplate{ID: id, Name: in.Name, Type: in.Type, Owner: in.Owner, Version: defStr(in.Version, "v1.0"), Status: defStr(in.Status, "Draft"), Clauses: in.Clauses}
	if t.Clauses == nil {
		t.Clauses = []string{}
	}
	out, err := g.gov.UpsertTemplate(r.Context(), t)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, out)
}

func (g *GovernanceController) DeleteTemplate(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "templates.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteTemplate(r.Context(), lastPathSegment(r))) {
		return
	}
	views.NoContent(w)
}

// ---------------- Clauses ----------------

func (g *GovernanceController) ListClauses(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "clauses.read") {
		return
	}
	list, err := g.gov.ListClauses(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) UpsertClause(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "clauses.update") {
		return
	}
	var in models.ClauseInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		views.Error(w, http.StatusBadRequest, "title is required")
		return
	}
	id := in.ID
	if id == "" {
		id = models.NewGovID("GCL")
	}
	c := models.GovClause{ID: id, Title: in.Title, Risk: defStr(in.Risk, "Medium"), Approved: in.Approved, Owner: in.Owner, Text: in.Text}
	out, err := g.gov.UpsertClause(r.Context(), c)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, out)
}

func (g *GovernanceController) DeleteClause(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "clauses.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteClause(r.Context(), lastPathSegment(r))) {
		return
	}
	views.NoContent(w)
}

// ---------------- Budgets ----------------

func (g *GovernanceController) ListBudgets(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "budgets.read") {
		return
	}
	list, err := g.gov.ListBudgets(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) UpsertBudget(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "budgets.update") {
		return
	}
	var in models.BudgetInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Code) == "" {
		views.Error(w, http.StatusBadRequest, "code is required")
		return
	}
	status, ok := models.NormalizeBudgetStatus(in.Status)
	if !ok {
		views.Error(w, http.StatusBadRequest, "status must be Open or Closed")
		return
	}
	out, err := g.gov.UpsertBudget(r.Context(), models.GovBudget{Code: in.Code, Name: in.Name, Owner: in.Owner, Approved: in.Approved, Committed: in.Committed, Paid: in.Paid, Status: status})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, out)
}

// PatchBudget updates one budget line, including its code.
//
// The upsert POST cannot express a rename: the code is the primary key, so
// POSTing a corrected code inserts a second line and leaves the original with
// the same approved/committed/paid figures on it — the budget appears twice and
// every total that sums the register doubles.
func (g *GovernanceController) PatchBudget(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "budgets.update") {
		return
	}
	from := strings.TrimSpace(pathSegmentAfter(r, "budgets"))
	existing, err := g.gov.GetBudget(r.Context(), from)
	if g.handleErr(w, err) {
		return
	}
	var in models.BudgetInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	to := strings.TrimSpace(in.Code)
	if to == "" {
		to = existing.Code
	}
	if to != existing.Code {
		if _, err := g.gov.GetBudget(r.Context(), to); err == nil {
			views.Error(w, http.StatusConflict, "a budget with that code already exists")
			return
		}
	}
	status, ok := models.NormalizeBudgetStatus(in.Status)
	if !ok {
		views.Error(w, http.StatusBadRequest, "status must be Open or Closed")
		return
	}
	out, err := g.gov.RenameBudget(r.Context(), from, to, models.GovBudget{
		Name: in.Name, Owner: in.Owner, Approved: in.Approved, Committed: in.Committed, Paid: in.Paid, Status: status,
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, out)
}

func (g *GovernanceController) DeleteBudget(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "budgets.delete") {
		return
	}
	code := lastPathSegment(r)
	if g.handleErr(w, g.gov.DeleteBudget(r.Context(), code)) {
		return
	}
	g.publishBudget(r, "contracts.budget.deleted", code, "")
	views.NoContent(w)
}

// CloseBudget retires a budget line: it stays in the register and its totals,
// but no requisition can be charged to it. ReopenBudget undoes that.
func (g *GovernanceController) CloseBudget(w http.ResponseWriter, r *http.Request) {
	g.setBudgetStatus(w, r, models.BudgetClosed, "contracts.budget.closed")
}

func (g *GovernanceController) ReopenBudget(w http.ResponseWriter, r *http.Request) {
	g.setBudgetStatus(w, r, models.BudgetOpen, "contracts.budget.reopened")
}

func (g *GovernanceController) setBudgetStatus(w http.ResponseWriter, r *http.Request, status, event string) {
	if !requirePerm(r.Context(), g.model, w, "budgets.update") {
		return
	}
	out, changed, err := g.gov.SetBudgetStatus(r.Context(), pathSegmentAfter(r, "budgets"), status)
	if g.handleErr(w, err) {
		return
	}
	if changed {
		g.publishBudget(r, event, out.Code, out.Status)
	}
	views.JSON(w, http.StatusOK, out)
}

// publishBudget tells other services a budget line was closed, reopened or
// deleted. No service keeps a copy of contract-management budget codes today
// (procurement receives budgetCode on contracts.requisition.approved but
// charges its own department budget), so this is for future holders.
func (g *GovernanceController) publishBudget(r *http.Request, event, code, status string) {
	if g.events == nil {
		return
	}
	g.events.PublishCommercial(r.Context(), event, map[string]any{"budgetCode": code, "status": status}, code)
}

// refuseClosedBudget answers 409 when a requisition is charged to a closed
// budget line. An unknown code is left alone: budget codes on requisitions
// are free text, and imported ones may not be in this register.
func (g *GovernanceController) refuseClosedBudget(w http.ResponseWriter, r *http.Request, code string) bool {
	code = strings.TrimSpace(code)
	if code == "" {
		return false
	}
	b, err := g.gov.GetBudget(r.Context(), code)
	if err != nil || b.Status != models.BudgetClosed {
		return false
	}
	views.Error(w, http.StatusConflict, "budget line "+code+" is closed; charge the requisition to an open budget line")
	return true
}

// ---------------- Closeout ----------------

func (g *GovernanceController) GetCloseout(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "closeout.read") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	co, err := g.gov.GetCloseout(r.Context(), c.ID)
	if err != nil {
		// Default empty checklist when none exists yet.
		views.JSON(w, http.StatusOK, models.GovCloseout{ContractID: c.ID, Status: "Open"})
		return
	}
	views.JSON(w, http.StatusOK, co)
}

func (g *GovernanceController) UpsertCloseout(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "closeout.update") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	cur, err := g.gov.GetCloseout(r.Context(), c.ID)
	if err != nil {
		cur = &models.GovCloseout{ContractID: c.ID, Status: "Open"}
	}
	var in models.CloseoutInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	applyCloseout(cur, in)
	out, err := g.gov.UpsertCloseout(r.Context(), *cur)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, out)
}

// ---------------- helpers ----------------

func defStr(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

func applyCloseout(c *models.GovCloseout, in models.CloseoutInput) {
	if in.FinalAccount != nil {
		c.FinalAccount = *in.FinalAccount
	}
	if in.RetentionDecision != nil {
		c.RetentionDecision = *in.RetentionDecision
	}
	if in.DefectsLiability != nil {
		c.DefectsLiability = *in.DefectsLiability
	}
	if in.DocumentsComplete != nil {
		c.DocumentsComplete = *in.DocumentsComplete
	}
	if in.UnresolvedVariations != nil {
		c.UnresolvedVariations = *in.UnresolvedVariations
	}
	if in.FinalReport != nil {
		c.FinalReport = *in.FinalReport
	}
	if in.Status != nil {
		c.Status = *in.Status
	}
}

// requireProcurementApproval gates conversion on procurement's decision.
// CONTRACTS_REQUIRE_PROCUREMENT_APPROVAL=false turns the gate off (e.g. while
// the procurement consumer is not deployed).
func requireProcurementApproval() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("CONTRACTS_REQUIRE_PROCUREMENT_APPROVAL")), "false")
}

// RequireProcurementApproval reports CONTRACTS_REQUIRE_PROCUREMENT_APPROVAL as
// the code reads it, for the admin settings report.
func RequireProcurementApproval() bool { return requireProcurementApproval() }
