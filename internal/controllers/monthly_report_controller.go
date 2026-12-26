package controllers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/xuri/excelize/v2"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// Monthly-report endpoints (contractors, per-period progress reports, IPC
// valuations, and the executive-summary rollup) that back the Construction
// Department monthly-report workbook. They hang off GovernanceController so
// they share its GovStore + permission model.

// ----- Contractors -----

func (g *GovernanceController) ListContractors(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contractors.read") {
		return
	}
	list, err := g.gov.ListContractors(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// ListSupplierParties is the supplier master (mirrored from
// party.vendor.upserted) for linking a contractor to a supplier; ?q= filters
// by name or code.
func (g *GovernanceController) ListSupplierParties(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contractors.read") {
		return
	}
	list, err := g.gov.ListSupplierParties(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// validPartyID accepts an empty value (unlinked) or a UUID, the platform's
// party id. Anything else is refused with 400.
func validPartyID(w http.ResponseWriter, raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", true
	}
	if _, err := uuid.Parse(v); err != nil {
		views.Error(w, http.StatusBadRequest, "partyId must be a supplier party id (UUID)")
		return "", false
	}
	return strings.ToLower(v), true
}

func (g *GovernanceController) GetContractor(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contractors.read") {
		return
	}
	c, err := g.gov.GetContractor(r.Context(), pathSegmentAfter(r, "contractors"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, c)
}

func (g *GovernanceController) CreateContractor(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contractors.create") {
		return
	}
	var in models.GovContractorInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		views.Error(w, http.StatusBadRequest, "name is required")
		return
	}
	partyID, ok := validPartyID(w, in.PartyID)
	if !ok {
		return
	}
	created, err := g.gov.CreateContractor(r.Context(), models.GovContractor{
		PartyID:        partyID,
		ID:             models.NewGovID("CON"),
		Name:           strings.TrimSpace(in.Name),
		Contact:        in.Contact,
		PlatformUserID: strings.TrimSpace(in.PlatformUserID),
		UserEmail:      strings.TrimSpace(in.UserEmail),
		Company:        in.Company,
		Code:           in.Code,
		Username:       in.Username,
		Type:           in.Type,
		Address:        in.Address,
		Phone:          in.Phone,
		Email:          in.Email,
		PaymentDetails: in.PaymentDetails,
		Trade:          in.Trade,
		Status:         in.Status,
		Notes:          in.Notes,
		Attachments:    in.Attachments,
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, created)
}

// ----- Project managers (governed dropdown source for the contract form) -----

func (g *GovernanceController) ListProjectManagers(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.read") {
		return
	}
	list, err := g.gov.ListProjectManagers(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) CreateProjectManager(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.update") {
		return
	}
	var in models.GovProjectManagerInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		views.Error(w, http.StatusBadRequest, "name is required")
		return
	}
	created, err := g.gov.CreateProjectManager(r.Context(), models.GovProjectManager{
		ID:    models.NewGovID("GPM"),
		Name:  strings.TrimSpace(in.Name),
		Email: strings.TrimSpace(in.Email),
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) DeleteProjectManager(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.update") {
		return
	}
	if g.handleErr(w, g.gov.DeleteProjectManager(r.Context(), pathSegmentAfter(r, "project-managers"))) {
		return
	}
	views.NoContent(w)
}

func (g *GovernanceController) PatchContractor(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contractors.update") {
		return
	}
	existing, err := g.gov.GetContractor(r.Context(), pathSegmentAfter(r, "contractors"))
	if g.handleErr(w, err) {
		return
	}
	var p models.GovContractorPatch
	if err := decodeJSON(r, &p); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	wasActive := contractorActive(existing.Status)
	prevParty := existing.PartyID
	p.ApplyTo(existing)
	if p.PartyID != nil {
		partyID, ok := validPartyID(w, *p.PartyID)
		if !ok {
			return
		}
		existing.PartyID = partyID
	}
	existing.PlatformUserID = strings.TrimSpace(existing.PlatformUserID)
	existing.UserEmail = strings.TrimSpace(existing.UserEmail)
	updated, err := g.gov.UpdateContractor(r.Context(), *existing)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	if updated.PartyID != prevParty {
		// The supplier behind this contractor changed: copies of its
		// contracts must follow to the new supplier.
		g.syncContractorContracts(r.Context(), updated.ID)
	}
	switch nowActive := contractorActive(updated.Status); {
	case wasActive && !nowActive:
		g.publishContractor(r, "contracts.contractor.deactivated", updated)
	case !wasActive && nowActive:
		g.publishContractor(r, "contracts.contractor.reactivated", updated)
	}
	views.JSON(w, http.StatusOK, updated)
}

// contractorActive reads the free-text status: blank and "Active" are active,
// anything else (Inactive, Suspended, Blacklisted) is not.
func contractorActive(status string) bool {
	s := strings.TrimSpace(status)
	return s == "" || strings.EqualFold(s, "Active")
}

// publishContractor tells other services a contractor was retired, brought
// back or deleted. Finance AP books contract payments under the contractor's
// name, so it is the expected listener.
func (g *GovernanceController) publishContractor(r *http.Request, event string, c *models.GovContractor) {
	if g.events == nil || c == nil {
		return
	}
	g.events.PublishCommercial(r.Context(), event, map[string]any{
		"contractorId": c.ID, "name": c.Name, "company": c.Company, "code": c.Code, "status": c.Status,
	}, c.ID)
}

func (g *GovernanceController) DeleteContractor(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contractors.delete") {
		return
	}
	id := pathSegmentAfter(r, "contractors")
	existing, err := g.gov.GetContractor(r.Context(), id)
	if g.handleErr(w, err) {
		return
	}
	if g.handleErr(w, g.gov.DeleteContractor(r.Context(), id)) {
		return
	}
	g.publishContractor(r, "contracts.contractor.deleted", existing)
	views.NoContent(w)
}

// ----- Progress reports -----

func (g *GovernanceController) ListContractReports(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "progressreports.read") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	list, err := g.gov.ListProgressReports(r.Context(), c.ID)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) ListReportsByPeriod(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "progressreports.read") {
		return
	}
	// No period lists the whole portfolio (newest period first). The register
	// screen in the Contract Manager app has no period to ask with; requiring
	// one here left that tab reading 400 and rendering empty.
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	list, err := g.gov.ListProgressReportsByPeriod(r.Context(), period)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// UpsertContractReport creates or replaces a contract's report for a period.
func (g *GovernanceController) UpsertContractReport(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "progressreports.update") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	var in models.ProgressReportInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Period) == "" {
		views.Error(w, http.StatusBadRequest, "period is required")
		return
	}
	rep := models.ProgressReport{
		ID:                 models.NewGovID("PRG"),
		ContractID:         c.ID,
		Period:             strings.TrimSpace(in.Period),
		Progress:           clampProgress(in.Progress),
		ExecutionStatus:    in.ExecutionStatus,
		CurrentActivity:    in.CurrentActivity,
		Accomplishments:    in.Accomplishments,
		Challenges:         in.Challenges,
		Interventions:      in.Interventions,
		Responsible:        in.Responsible,
		TargetDate:         in.TargetDate,
		ProposedStart:      in.ProposedStart,
		ProposedCompletion: in.ProposedCompletion,
		Duration:           in.Duration,
		PlannedNext:        in.PlannedNext,
		PlannedProgress:    clampProgress(in.PlannedProgress),
	}
	saved, err := g.gov.UpsertProgressReport(r.Context(), rep)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, saved)
}

func (g *GovernanceController) DeleteReport(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "progressreports.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteProgressReport(r.Context(), pathSegmentAfter(r, "reports"))) {
		return
	}
	views.NoContent(w)
}

// ----- Valuations -----

func (g *GovernanceController) ListValuations(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "valuations.read") {
		return
	}
	list, err := g.gov.ListValuations(r.Context(), strings.TrimSpace(r.URL.Query().Get("period")))
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) GetValuation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "valuations.read") {
		return
	}
	v, err := g.gov.GetValuation(r.Context(), pathSegmentAfter(r, "valuations"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, v)
}

func (g *GovernanceController) CreateValuation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "valuations.create") {
		return
	}
	var in models.ValuationInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.ContractorName) == "" {
		views.Error(w, http.StatusBadRequest, "contractorName is required")
		return
	}
	status := valuationStatusOrDefault(in.Status, models.ValuationDraft)
	if status == "" {
		views.Error(w, http.StatusBadRequest, "invalid status")
		return
	}
	created, err := g.gov.CreateValuation(r.Context(), models.Valuation{
		ID:                       models.NewGovID("VAL"),
		ContractorID:             in.ContractorID,
		ContractorName:           strings.TrimSpace(in.ContractorName),
		Period:                   in.Period,
		ContractSum:              in.ContractSum,
		AmountPaid:               in.AmountPaid,
		VerifiedValueOwed:        in.VerifiedValueOwed,
		ConsultantRecommendation: in.ConsultantRecommendation,
		CEOApproval:              in.CEOApproval,
		Remarks:                  in.Remarks,
		VerifiedDate:             in.VerifiedDate,
		Reference:                strings.TrimSpace(in.Reference),
		DueDate:                  in.DueDate,
		Currency:                 normalizeValuationCurrency(in.Currency),
		Division:                 in.Division,
		Tax:                      in.Tax,
		Status:                   status,
		Attachments:              in.Attachments,
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) UpdateValuation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "valuations.update") {
		return
	}
	existing, err := g.gov.GetValuation(r.Context(), pathSegmentAfter(r, "valuations"))
	if g.handleErr(w, err) {
		return
	}
	var in models.ValuationInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	existing.ContractorID = in.ContractorID
	if strings.TrimSpace(in.ContractorName) != "" {
		existing.ContractorName = strings.TrimSpace(in.ContractorName)
	}
	existing.Period = in.Period
	existing.ContractSum = in.ContractSum
	existing.AmountPaid = in.AmountPaid
	existing.VerifiedValueOwed = in.VerifiedValueOwed
	existing.ConsultantRecommendation = in.ConsultantRecommendation
	existing.CEOApproval = in.CEOApproval
	existing.Remarks = in.Remarks
	existing.VerifiedDate = in.VerifiedDate
	existing.Reference = strings.TrimSpace(in.Reference)
	existing.DueDate = in.DueDate
	existing.Currency = normalizeValuationCurrency(in.Currency)
	existing.Division = in.Division
	existing.Tax = in.Tax
	existing.Attachments = in.Attachments
	// This handler rebuilds the row from the input rather than merging a patch,
	// so an omitted status would zero a real one. Keep what is stored when the
	// payload says nothing; reject a value that is not a status at all.
	status := valuationStatusOrDefault(in.Status, existing.Status)
	if status == "" {
		views.Error(w, http.StatusBadRequest, "invalid status")
		return
	}
	existing.Status = status
	updated, err := g.gov.UpdateValuation(r.Context(), *existing)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, updated)
}

// valuationStatusOrDefault resolves an incoming status: empty falls back to
// `fallback`, a recognised value is kept, and anything else returns "" so the
// caller can answer 400 rather than storing a status nothing will match on.
func valuationStatusOrDefault(in, fallback models.ValuationStatus) models.ValuationStatus {
	trimmed := models.ValuationStatus(strings.TrimSpace(string(in)))
	if trimmed == "" {
		if fallback == "" {
			return models.ValuationDraft
		}
		return fallback
	}
	if !trimmed.Valid() {
		return ""
	}
	return trimmed
}

// The platform's base currency is UGX and the app sends the code uppercased,
// but an import or a hand-rolled client may not. Store one spelling so grouping
// a period's valuations by currency does not split "ugx" from "UGX".
func normalizeValuationCurrency(in string) string {
	return strings.ToUpper(strings.TrimSpace(in))
}

func (g *GovernanceController) DeleteValuation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "valuations.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteValuation(r.Context(), pathSegmentAfter(r, "valuations"))) {
		return
	}
	views.NoContent(w)
}

// ----- Challenges register -----

func (g *GovernanceController) ListChallenges(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "challenges.read") {
		return
	}
	q := r.URL.Query()
	list, err := g.gov.ListChallenges(r.Context(), strings.TrimSpace(q.Get("period")), strings.TrimSpace(q.Get("contractId")))
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) GetChallenge(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "challenges.read") {
		return
	}
	c, err := g.gov.GetChallenge(r.Context(), pathSegmentAfter(r, "challenges"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, c)
}

func (g *GovernanceController) CreateChallenge(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "challenges.create") {
		return
	}
	var in models.ChallengeInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Period) == "" {
		views.Error(w, http.StatusBadRequest, "period is required")
		return
	}
	if strings.TrimSpace(in.Description) == "" {
		views.Error(w, http.StatusBadRequest, "description is required")
		return
	}
	contractID, ok := g.challengeContract(w, r, in.ContractID, "")
	if !ok {
		return
	}
	created, err := g.gov.CreateChallenge(r.Context(), models.Challenge{
		ID:          models.NewGovID("GCHL"),
		ContractID:  contractID,
		Period:      strings.TrimSpace(in.Period),
		Category:    in.Category,
		Description: strings.TrimSpace(in.Description),
		Affected:    in.Affected,
		Priority:    valOr(in.Priority, "Medium"),
		Action:      in.Action,
		Owner:       in.Owner,
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) UpdateChallenge(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "challenges.update") {
		return
	}
	existing, err := g.gov.GetChallenge(r.Context(), pathSegmentAfter(r, "challenges"))
	if g.handleErr(w, err) {
		return
	}
	var in models.ChallengeInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	existing.Category = in.Category
	if strings.TrimSpace(in.Description) != "" {
		existing.Description = strings.TrimSpace(in.Description)
	}
	existing.Affected = in.Affected
	if strings.TrimSpace(in.Priority) != "" {
		existing.Priority = in.Priority
	}
	existing.Action = in.Action
	existing.Owner = in.Owner
	contractID, ok := g.challengeContract(w, r, in.ContractID, existing.ContractID)
	if !ok {
		return
	}
	existing.ContractID = contractID
	updated, err := g.gov.UpdateChallenge(r.Context(), *existing)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, updated)
}

// challengeContract resolves the contract a challenge names: nil keeps current,
// "" unlinks, anything else must be a contract that exists (404 otherwise).
func (g *GovernanceController) challengeContract(w http.ResponseWriter, r *http.Request, in *string, current string) (string, bool) {
	if in == nil {
		return current, true
	}
	id := strings.TrimSpace(*in)
	if id == "" || id == current {
		return id, true
	}
	if _, err := g.gov.GetContract(r.Context(), id); err != nil {
		if errors.Is(err, persistence.ErrGovNotFound) {
			views.Error(w, http.StatusBadRequest, "contractId: no such contract")
			return "", false
		}
		views.WriteError(w, err)
		return "", false
	}
	return id, true
}

func (g *GovernanceController) DeleteChallenge(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "challenges.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteChallenge(r.Context(), pathSegmentAfter(r, "challenges"))) {
		return
	}
	views.NoContent(w)
}

// ----- Action-item tracker -----

func (g *GovernanceController) ListActionItems(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "actionitems.read") {
		return
	}
	list, err := g.gov.ListActionItems(r.Context(), strings.TrimSpace(r.URL.Query().Get("period")))
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) GetActionItem(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "actionitems.read") {
		return
	}
	a, err := g.gov.GetActionItem(r.Context(), pathSegmentAfter(r, "action-items"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, a)
}

func (g *GovernanceController) CreateActionItem(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "actionitems.create") {
		return
	}
	var in models.ActionItemInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Period) == "" {
		views.Error(w, http.StatusBadRequest, "period is required")
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		views.Error(w, http.StatusBadRequest, "text is required")
		return
	}
	created, err := g.gov.CreateActionItem(r.Context(), models.ActionItem{
		ID:       models.NewGovID("GACT"),
		Period:   strings.TrimSpace(in.Period),
		Priority: valOr(in.Priority, "Medium"),
		Text:     strings.TrimSpace(in.Text),
		Party:    in.Party,
		Target:   in.Target,
		Status:   valOr(in.Status, "Pending"),
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) UpdateActionItem(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "actionitems.update") {
		return
	}
	existing, err := g.gov.GetActionItem(r.Context(), pathSegmentAfter(r, "action-items"))
	if g.handleErr(w, err) {
		return
	}
	var in models.ActionItemInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if period := strings.TrimSpace(in.Period); period != "" {
		existing.Period = period
	}
	if strings.TrimSpace(in.Priority) != "" {
		existing.Priority = in.Priority
	}
	if strings.TrimSpace(in.Text) != "" {
		existing.Text = strings.TrimSpace(in.Text)
	}
	existing.Party = in.Party
	existing.Target = in.Target
	if strings.TrimSpace(in.Status) != "" {
		existing.Status = in.Status
	}
	updated, err := g.gov.UpdateActionItem(r.Context(), *existing)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) DeleteActionItem(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "actionitems.delete") {
		return
	}
	if g.handleErr(w, g.gov.DeleteActionItem(r.Context(), pathSegmentAfter(r, "action-items"))) {
		return
	}
	views.NoContent(w)
}

// valOr returns v trimmed, or fallback when v is blank.
func valOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
}

// ----- Executive summary rollup -----

func (g *GovernanceController) MonthlySummaryReport(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "reports.read") {
		return
	}
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	contracts, err := g.gov.ListContracts(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	var reports []models.ProgressReport
	if period != "" {
		reports, err = g.gov.ListProgressReportsByPeriod(r.Context(), period)
		if err != nil {
			views.WriteError(w, err)
			return
		}
	}
	views.JSON(w, http.StatusOK, models.BuildMonthlySummary(period, contracts, reports))
}

// ----- Excel export (regenerate the MR workbook) -----

// ExportMonthlyReportXLSX streams a five-section .xlsx workbook (Executive
// Summary, Tracker, Contractors verified) rebuilt from the stored data for a
// period.
func (g *GovernanceController) ExportMonthlyReportXLSX(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "reports.read") {
		return
	}
	period := strings.TrimSpace(r.URL.Query().Get("period"))
	if period == "" {
		views.Error(w, http.StatusBadRequest, "period query parameter is required")
		return
	}

	contracts, err := g.gov.ListContracts(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	reports, err := g.gov.ListProgressReportsByPeriod(r.Context(), period)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	valuations, err := g.gov.ListValuations(r.Context(), period)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	reportByContract := make(map[string]models.ProgressReport, len(reports))
	for _, rep := range reports {
		reportByContract[rep.ContractID] = rep
	}

	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	f.SetSheetName("Sheet1", "Executive Summary")

	// Executive Summary
	sum := models.BuildMonthlySummary(period, contracts, reports)
	setRow(f, "Executive Summary", 1, "INSPIRE AFRICA GROUP – EXECUTIVE SUMMARY", period)
	setRow(f, "Executive Summary", 2, "Total Contracts", "Completed", "Ongoing", "Halted", "Paused", "Not Started", "Total Value", "Total Received")
	setRow(f, "Executive Summary", 3,
		strconv.Itoa(sum.TotalContracts), strconv.Itoa(sum.Completed), strconv.Itoa(sum.Ongoing),
		strconv.Itoa(sum.Halted), strconv.Itoa(sum.Paused), strconv.Itoa(sum.NotStarted),
		strconv.FormatInt(sum.TotalValue, 10), strconv.FormatInt(sum.TotalReceived, 10))
	setRow(f, "Executive Summary", 5, "Contractor", "Total", "Completed", "Ongoing", "Halted", "Paused", "Not Started", "Avg Progress")
	row := 6
	for _, cs := range sum.ByContractor {
		setRow(f, "Executive Summary", row, cs.Contractor, strconv.Itoa(cs.Total), strconv.Itoa(cs.Completed),
			strconv.Itoa(cs.Ongoing), strconv.Itoa(cs.Halted), strconv.Itoa(cs.Paused), strconv.Itoa(cs.NotStarted),
			strconv.Itoa(cs.AvgProgress)+"%")
		row++
	}

	// Tracker
	_, _ = f.NewSheet("Tracker")
	setRow(f, "Tracker", 1, "S/N", "Contractor", "Contract Details", "Contract Amount (UGX)", "Variation (UGX)",
		"Received Amount (UGX)", "Progress (%)", "Status", "Current Activity", "Accomplishments", "Challenges",
		"Interventions Required", "Planned Completion Date", "Planned Activities")
	tr := 2
	for i, c := range contracts {
		rep := reportByContract[c.ID]
		setRow(f, "Tracker", tr,
			strconv.Itoa(i+1), c.Contractor, c.Name,
			strconv.FormatInt(c.Value, 10), strconv.FormatInt(c.VariationTotal, 10),
			strconv.FormatInt(c.Received, 10), strconv.Itoa(c.Progress)+"%", string(c.ExecutionStatus),
			rep.CurrentActivity, rep.Accomplishments, rep.Challenges, rep.Interventions,
			c.PlannedCompletion, rep.PlannedNext)
		tr++
	}

	// Contractors verified
	_, _ = f.NewSheet("Contractors verified")
	setRow(f, "Contractors verified", 1, "S/No", "Contractor Name", "Contract Sum (UGX)", "Amount Paid to Date (UGX)",
		"Verified Value Owed (UGX)", "Consultant Recommendation", "CEO Approval", "Remarks")
	vr := 2
	for i, v := range valuations {
		setRow(f, "Contractors verified", vr,
			strconv.Itoa(i+1), v.ContractorName, strconv.FormatInt(v.ContractSum, 10),
			strconv.FormatInt(v.AmountPaid, 10), strconv.FormatInt(v.VerifiedValueOwed, 10),
			strconv.FormatInt(v.ConsultantRecommendation, 10), strconv.FormatInt(v.CEOApproval, 10), v.Remarks)
		vr++
	}

	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", `attachment; filename="monthly-report-`+period+`.xlsx"`)
	if err := f.Write(w); err != nil {
		views.WriteError(w, err)
		return
	}
}

// setRow writes a sequence of cell values starting at column A of the given row.
func setRow(f *excelize.File, sheet string, row int, values ...string) {
	for i, v := range values {
		cellRef, err := excelize.CoordinatesToCellName(i+1, row)
		if err != nil {
			continue
		}
		_ = f.SetCellStr(sheet, cellRef, v)
	}
}
