package controllers

import (
	"context"
	"net/http"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// ReleaseRetention lets retention go to the contractor and tells finance, which
// then raises a payable for it (contract.retention.released).
//
// Why an explicit action and not a trigger: closeout's retention_decision is a
// checklist tick meaning "someone decided"; it carries neither an amount nor
// whether the decision was to release or to withhold, and acceptance or the end
// of the defects period have no dated fields in this service. Letting any of
// them move money would release retention by accident. A person with
// closeout.update says how much and why, once the contract is ready.
//
// POST /contracts/:id/retention/release {amount?, currency?, reason}
// amount defaults to everything still held in that currency; more than is held
// is refused.
func (g *GovernanceController) ReleaseRetention(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "closeout.update") {
		return
	}
	who, ok := g.approver(w, r, "")
	if !ok {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	var in models.RetentionReleaseInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		views.Error(w, http.StatusBadRequest, "say why the retention is being released")
		return
	}
	currency := contractCurrency(c.EffectiveCurrency(in.Currency))
	var out *models.GovRetentionRelease
	err = g.gov.InTx(r.Context(), func(ctx context.Context) error {
		rel, rerr := g.gov.ReleaseRetention(ctx, *c, func(held func(string) int64) (*models.GovRetentionRelease, error) {
			h := held(currency)
			amt := h
			if in.Amount != nil {
				amt = *in.Amount
			}
			switch {
			case amt <= 0 && in.Amount == nil:
				return nil, &models.RefusedError{Msg: "no retention is held on this contract in " + currency + " to release"}
			case amt <= 0:
				return nil, &models.RefusedError{Msg: "the amount to release must be more than zero"}
			case amt > h:
				return nil, &models.RefusedError{Msg: "cannot release more retention than is held: the contract holds less than the amount asked for in " + currency}
			}
			return &models.GovRetentionRelease{
				ID: models.NewGovID("GRET"), ContractID: c.ID, Amount: amt,
				Currency: currency, Reason: reason, ReleasedBy: who.StoredName(),
			}, nil
		})
		if rerr != nil {
			return rerr
		}
		out = rel
		if g.events == nil {
			return nil
		}
		return g.events.PublishCommercialTx(ctx, "contract.retention.released", map[string]any{
			"releaseId": rel.ID, "contractId": c.ID, "contractRef": c.Number, "contractNumber": c.Number,
			"contractor": c.Contractor, "partyId": g.contractorPartyID(ctx, c.ContractorID),
			"amount": rel.Amount, "currency": currency, "contractCurrency": c.MainCurrency(),
			"reason": rel.Reason, "department": c.Department, "pmProjectId": c.PMProjectID,
		}, rel.ID)
	})
	if err != nil {
		g.handleErr(w, err)
		return
	}
	g.syncContract(r.Context(), c.ID)
	g.postContractSystem(c.ID, "Retention released (by "+who.StoredName()+"): "+reason)
	views.JSON(w, http.StatusOK, out)
}
