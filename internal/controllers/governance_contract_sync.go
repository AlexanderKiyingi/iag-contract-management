package controllers

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// Contract sync: every governance contract, whole, for services that keep a
// copy (procurement lists each one as a supplier contract it can order
// against). The older contracts.contract.* events only fire for contracts
// linked to a PM project and carry too little for that, so this is a separate
// pair of events. Each carries the contract as it now stands, read back from
// the store after the write, keyed on the contract id so one contract's events
// stay in order on the topic.

// contractSyncData is the payload of TypeGovContractSynced.
func contractSyncData(c models.GovContract, partyID string) map[string]any {
	return map[string]any{
		"contractId":   c.ID,
		"number":       c.Number,
		"name":         c.Name,
		"contractor":   c.Contractor,
		"contractorId": c.ContractorID,
		// The supplier party the contractor is linked to ("" when not
		// linked): how procurement finds its own vendor for the contract.
		"partyId":     partyID,
		"type":        c.Type,
		"department":  c.Department,
		"startDate":   c.StartDate,
		"endDate":     c.EndDate,
		"value":       c.Value,
		"currency":    contractCurrency(c.Currency),
		"otherValues": otherValuesOrEmpty(c.OtherValues),
		"status":      string(c.Status),
		"pmProjectId": c.PMProjectID,
		"managerName": strings.TrimSpace(c.PM),
		"updatedAt":   c.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000000Z07:00"),
	}
}

// syncContract publishes the contract as it now stands. It reads the contract
// back rather than trusting the caller's copy, because several writes (variation
// approval, end-date extension) change it in SQL. Best effort: a failure is
// logged by the bus and the business write it follows has already succeeded;
// the republish route repairs anything missed.
func (g *GovernanceController) syncContract(ctx context.Context, id string) {
	if g.events == nil || strings.TrimSpace(id) == "" {
		return
	}
	asOf := time.Now()
	c, err := g.gov.GetContract(ctx, id)
	if err != nil || c == nil {
		return
	}
	g.events.PublishCommercial(ctx, events.TypeGovContractSynced,
		g.withPosition(ctx, contractSyncData(*c, g.contractorPartyID(ctx, c.ContractorID)), *c, asOf), c.ID)
}

// withPosition adds where the contract's payments stand (paymentPosition), for
// the project and procurement copies. asOf is taken before the contract was
// read, so of two overlapping sends the one that read first counts as older.
// If the payments cannot be read the key is left out, and copies keep the
// position they have.
func (g *GovernanceController) withPosition(ctx context.Context, data map[string]any, c models.GovContract, asOf time.Time) map[string]any {
	pos, err := g.gov.PaymentPosition(ctx, c, asOf)
	if err != nil {
		slog.Warn("contract payment position not sent", "contract", c.Number, "err", err)
		return data
	}
	data["paymentPosition"] = pos
	return data
}

// syncContractRemoved tells copies the contract is gone.
func (g *GovernanceController) syncContractRemoved(ctx context.Context, c models.GovContract) {
	if g.events == nil {
		return
	}
	g.events.PublishCommercial(ctx, events.TypeGovContractRemoved, map[string]any{
		"contractId": c.ID,
		"number":     c.Number,
	}, c.ID)
}

// syncContractorContracts republishes a contractor's contracts, after its
// supplier link changed, so copies pick up the new supplier.
func (g *GovernanceController) syncContractorContracts(ctx context.Context, contractorID string) {
	if g.events == nil || strings.TrimSpace(contractorID) == "" {
		return
	}
	list, err := g.gov.ListContracts(ctx)
	if err != nil {
		return
	}
	for _, c := range list {
		if c.ContractorID == contractorID {
			g.syncContract(ctx, c.ID)
		}
	}
}

// RepublishContracts publishes every governance contract again: the one-off
// fill for a service that starts keeping copies, and the repair for any event
// missed. Safe to repeat; consumers upsert on the contract id.
//
// POST /governance/contracts/republish
func (g *GovernanceController) RepublishContracts(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.update") {
		return
	}
	if g.events == nil || !g.events.Enabled() {
		views.Error(w, http.StatusServiceUnavailable, "the event bus is off; nothing can be republished")
		return
	}
	asOf := time.Now()
	list, err := g.gov.ListContracts(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	parties := map[string]string{}
	for _, c := range list {
		party, seen := parties[c.ContractorID]
		if !seen {
			party = g.contractorPartyID(r.Context(), c.ContractorID)
			parties[c.ContractorID] = party
		}
		g.events.PublishCommercial(r.Context(), events.TypeGovContractSynced,
			g.withPosition(r.Context(), contractSyncData(c, party), c, asOf), c.ID)
	}
	views.JSON(w, http.StatusOK, map[string]any{"republished": len(list)})
}
