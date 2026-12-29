package controllers

import (
	"context"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/hr"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// The contract manager: the person who runs a contract, picked from HR's staff
// list. They are told when their contract, or a variation or payment on it, is
// waiting for approval or decided, as well as the desk the notice is for.

// UseDirectory connects HR's staff list; nil leaves the picker unavailable.
func (g *GovernanceController) UseDirectory(d *hr.Directory) { g.people = d }

// ListPeople searches HR's working staff for the contract manager picker.
func (g *GovernanceController) ListPeople(w http.ResponseWriter, r *http.Request) {
	if !g.model.HasPermissionCtx(r.Context(), "contracts.create") && !requirePerm(r.Context(), g.model, w, "contracts.update") {
		return
	}
	list, err := g.people.Search(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		slog.WarnContext(r.Context(), "HR staff list could not be read", "error", err)
		views.Error(w, http.StatusServiceUnavailable, "HR's staff list could not be read")
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// validManagerEmail accepts blank or one plain address ("a@b.c", no name).
func validManagerEmail(s string) bool {
	if s == "" {
		return true
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}

// applyManagerPatch changes who manages the contract. The number and address
// belong to the person: naming someone else, or nobody, without giving theirs
// clears them, so notices never go to the previous manager.
func applyManagerPatch(c *models.GovContract, p models.GovContractPatch) {
	if p.PM != nil {
		if strings.TrimSpace(*p.PM) != strings.TrimSpace(c.PM) {
			c.ManagerEmployeeNo, c.ManagerEmail = "", ""
		}
		c.PM = *p.PM
	}
	if p.ManagerEmployeeNo != nil {
		c.ManagerEmployeeNo = strings.TrimSpace(*p.ManagerEmployeeNo)
	}
	if p.ManagerEmail != nil {
		c.ManagerEmail = strings.TrimSpace(*p.ManagerEmail)
	}
	if strings.TrimSpace(c.PM) == "" {
		c.ManagerEmployeeNo, c.ManagerEmail = "", ""
	}
}

// contractOf reads the contract a record is on, nil when it cannot.
func (g *GovernanceController) contractOf(ctx context.Context, id string) *models.GovContract {
	c, err := g.gov.GetContract(ctx, id)
	if err != nil {
		return nil
	}
	return c
}

// tellManager sends a notice to the contract's manager in person. It names no
// audience, so it reaches them and only them. Best effort, like the desk's.
func (g *GovernanceController) tellManager(ctx context.Context, c *models.GovContract, template string, vars map[string]string, id string) {
	if g.events == nil || c == nil || c.ManagerEmail == "" {
		return
	}
	g.events.PublishAlertTo(ctx, "", "", c.ManagerEmail, template, vars, id)
}

// forContractor is a contract as its contractor sees it: the manager's name,
// without the staff number and address kept for our own notices.
func forContractor(c models.GovContract) models.GovContract {
	c.ManagerEmployeeNo, c.ManagerEmail = "", ""
	return c
}
