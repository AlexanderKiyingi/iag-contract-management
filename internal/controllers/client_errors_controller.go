package controllers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// clip trims s and cuts it to n runes, so one noisy client cannot store
// unbounded text.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// RecordClientError stores a failure the desk hit. Any signed-in user may
// write one (the failure may be that they lack a permission); the name comes
// from the session.
func (g *GovernanceController) RecordClientError(w http.ResponseWriter, r *http.Request) {
	sess := g.model.SessionFromRequest(r.Context())
	if sess.Email == "" && sess.UserID == "" && sess.DisplayName == "" {
		views.Error(w, http.StatusUnauthorized, "sign in to record an error")
		return
	}
	var in models.ClientErrorInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	msg := clip(in.Message, 2000)
	if msg == "" {
		views.Error(w, http.StatusBadRequest, "message is required")
		return
	}
	status := in.Status
	if status < 0 || status > 999 {
		status = 0
	}
	saved, err := g.gov.RecordClientError(r.Context(), models.ClientError{
		User:       clip(g.actor(r), 200),
		Area:       clip(in.Area, 80),
		Action:     clip(in.Action, 200),
		Message:    msg,
		Page:       clip(in.Page, 300),
		Status:     status,
		ContractID: clip(in.ContractID, 80),
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusCreated, saved)
}

// ListClientErrors is read on the Audit log; anyone who can read contracts
// can read it, as with the rest of the log. ?limit= (default 200, max 1000).
func (g *GovernanceController) ListClientErrors(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.read") {
		return
	}
	limit := 200
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = min(n, 1000)
	}
	list, err := g.gov.ListClientErrors(r.Context(), limit)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}
