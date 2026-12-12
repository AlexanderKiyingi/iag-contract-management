package controllers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// Governance approval desk matrix admin API — see persistence/governance_chains.go
// and docs/PLATFORM_INTEGRATION.md. Every route needs
// contracts.manage_approval_chains (admins bypass, as everywhere).

// ApprovalChainInput is the PUT body. The chain key comes from the path.
type ApprovalChainInput struct {
	Label string `json:"label"`
	// TerminalLabel is optional and fixed per chain; a different value is refused.
	TerminalLabel string `json:"terminalLabel"`
	// NoSuccessiveApprover defaults to true when omitted.
	NoSuccessiveApprover *bool                    `json:"noSuccessiveApprover"`
	Desks                []models.GovApprovalDesk `json:"desks"`
}

// ListApprovalChains: GET /v1/governance/approval-chains. `items` is the stored
// matrix; `live` is what the running engine enforces (they differ only if the
// last load failed or another instance edited the matrix since this one
// loaded).
func (g *GovernanceController) ListApprovalChains(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermManageApprovalChains) {
		return
	}
	stored, err := g.gov.ListApprovalChains(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": stored, "live": models.GovernanceChains()})
}

// GetApprovalChain: GET /v1/governance/approval-chains/:chain.
func (g *GovernanceController) GetApprovalChain(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermManageApprovalChains) {
		return
	}
	c, err := g.gov.GetApprovalChain(r.Context(), pathSegmentAfter(r, "approval-chains"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, c)
}

// PutApprovalChain: PUT /v1/governance/approval-chains/:chain replaces the
// chain's desks and reloads the engine.
func (g *GovernanceController) PutApprovalChain(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermManageApprovalChains) {
		return
	}
	var in ApprovalChainInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	noSucc := true
	if in.NoSuccessiveApprover != nil {
		noSucc = *in.NoSuccessiveApprover
	}
	saved, err := g.gov.ReplaceApprovalChain(r.Context(), models.GovApprovalChain{
		ChainKey:             strings.TrimSpace(pathSegmentAfter(r, "approval-chains")),
		Label:                in.Label,
		TerminalLabel:        in.TerminalLabel,
		NoSuccessiveApprover: noSucc,
		Desks:                in.Desks,
	})
	if g.chainErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, saved)
}

// ReloadApprovalChains: POST /v1/governance/approval-chains/reload re-reads the
// stored matrix into the running engine (e.g. after an edit made on another
// instance or directly in the database).
func (g *GovernanceController) ReloadApprovalChains(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermManageApprovalChains) {
		return
	}
	if g.chainErr(w, g.gov.LoadApprovalChains(r.Context())) {
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"live": models.GovernanceChains()})
}

func (g *GovernanceController) chainErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, models.ErrGovChainInvalid):
		views.Error(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, persistence.ErrGovChainInFlight):
		views.Error(w, http.StatusConflict, err.Error())
	default:
		return g.handleErr(w, err)
	}
	return true
}
