package controllers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// actor is the session's display name/email, else "system" — the name
// recorded on activity entries. It never reads the request body.
func (g *GovernanceController) actor(r *http.Request) string {
	sess := g.model.SessionFromRequest(r.Context())
	if sess.DisplayName != "" {
		return sess.DisplayName
	}
	if sess.Email != "" {
		return sess.Email
	}
	return "system"
}

// approver is the verified session as a governance signer.
//
// The body's `by` is never an identity. It used to be: a caller could name
// anyone and sign as them, which defeated the rule that whoever cleared the
// previous stage may not clear the next. It is still accepted (older clients
// send it) and ignored; a value naming someone other than the session is
// logged. A session with no email or user id cannot sign at all, rather than
// signing as "system" — which the segregation rules exempt.
func (g *GovernanceController) approver(w http.ResponseWriter, r *http.Request, claimedBy string) (models.GovActor, bool) {
	a := models.GovActorFromSession(g.model.SessionFromRequest(r.Context()))
	if a.Anonymous() {
		views.Error(w, http.StatusForbidden, "your session carries no email or user id, so it cannot sign an approval stage")
		return a, false
	}
	if c := strings.TrimSpace(claimedBy); c != "" && !a.Matches(c) {
		slog.Warn("governance: ignoring body 'by' that names someone other than the session",
			"by", c, "session", a.ID, "path", r.URL.Path)
	}
	return a, true
}

// raiser is the session as the raiser of a new variation/requisition. Unlike
// approver it tolerates an anonymous session, recorded as "system", as before.
func (g *GovernanceController) raiser(r *http.Request) models.GovActor {
	a := models.GovActorFromSession(g.model.SessionFromRequest(r.Context()))
	if a.Anonymous() && a.DisplayName == "" {
		a.DisplayName = "system"
	}
	return a
}

// writeStageErr writes a refused stage action. Returns false when err is nil.
func writeStageErr(w http.ResponseWriter, err error, completeMsg string) bool {
	var sf *models.StageForbiddenError
	switch {
	case err == nil:
		return false
	case errors.As(err, &sf):
		views.Error(w, http.StatusForbidden, sf.Error())
	case errors.Is(err, models.ErrSelfSuccession), errors.Is(err, models.ErrSelfApproval):
		views.Error(w, http.StatusForbidden, err.Error())
	case errors.Is(err, models.ErrChainVersionUnavailable):
		views.Error(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, models.ErrReasonRequired):
		views.Error(w, http.StatusBadRequest, err.Error())
	default:
		views.Error(w, http.StatusUnprocessableEntity, completeMsg)
	}
	return true
}

// ----- Payments -----

// CreatePayment opens the payment workflow for a milestone (amount defaults to
// the milestone value, retention to the contract's).
func (g *GovernanceController) CreatePayment(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "payments.create") {
		return
	}
	mID := pathSegmentAfter(r, "milestones")
	ms, err := g.gov.GetMilestone(r.Context(), mID)
	if g.handleErr(w, err) {
		return
	}
	if existing, err := g.gov.GetPaymentByMilestone(r.Context(), mID); err == nil && existing != nil {
		views.JSON(w, http.StatusOK, existing) // idempotent
		return
	}
	contract, err := g.gov.GetContract(r.Context(), ms.ContractID)
	if g.handleErr(w, err) {
		return
	}
	var in models.CreatePaymentInput
	_ = decodeJSON(r, &in)
	amount := ms.Value
	if in.Amount != nil {
		amount = *in.Amount
	}
	if amount < 0 {
		views.Error(w, http.StatusBadRequest, "amount must not be negative")
		return
	}
	retention := contract.Retention
	if in.Retention != nil {
		retention = *in.Retention
	}
	// Retention is a percentage; clamp so payable = amount*(100-retention)/100
	// can never be negative or exceed the gross amount.
	if retention < 0 {
		retention = 0
	}
	if retention > 100 {
		retention = 100
	}
	g.gov.RefreshChains(r.Context())
	p := models.NewPayment(models.NewGovID("GPAY"), ms.ID, contract.ID, amount, retention)
	p.Currency = contract.EffectiveCurrency(ms.Currency)
	created, err := g.gov.CreatePayment(r.Context(), p)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.syncContract(r.Context(), created.ContractID)
	g.notifyPayment(r.Context(), *created)
	views.JSON(w, http.StatusCreated, created)
}

// ListPayments returns the payment queue across all milestones, filterable by
// ?contractId= and ?status= — the finance payment dashboard.
func (g *GovernanceController) ListPayments(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "payments.read") {
		return
	}
	list, err := g.gov.ListPayments(r.Context(),
		strings.TrimSpace(r.URL.Query().Get("contractId")),
		strings.TrimSpace(r.URL.Query().Get("status")))
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) GetPayment(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "payments.read") {
		return
	}
	p, err := g.gov.GetPayment(r.Context(), pathSegmentAfter(r, "payments"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, p)
}

// AdvancePayment completes the current pending stage. Authorizing the payment
// emits an event finance consumes to book the AP; marking paid flips the
// milestone to Paid.
// PatchPayment corrects a payment's amount or retention before anyone has
// approved it.
//
// A payment is raised from its milestone with the milestone's value and the
// contract's retention, and those defaults are sometimes wrong for the
// certificate actually being paid. Stage 0 means no approver has looked at it
// yet; from stage 1 the figures are what someone signed for, and the answer is
// to let the chain finish or raise a new payment.
func (g *GovernanceController) PatchPayment(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "payments.update") {
		return
	}
	p, err := g.gov.GetPayment(r.Context(), pathSegmentAfter(r, "payments"))
	if g.handleErr(w, err) {
		return
	}
	if p.Stage > 0 {
		views.Error(w, http.StatusConflict,
			"this payment has been approved at "+p.Status+" — its figures are fixed")
		return
	}
	var in models.GovPaymentPatch
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if in.Amount != nil {
		if *in.Amount < 0 {
			views.Error(w, http.StatusBadRequest, "amount cannot be negative")
			return
		}
		p.Amount = *in.Amount
	}
	if in.Retention != nil {
		if *in.Retention < 0 || *in.Retention > 100 {
			views.Error(w, http.StatusBadRequest, "retention must be a percentage between 0 and 100")
			return
		}
		p.Retention = *in.Retention
	}
	p.RecomputePayable()
	updated, err := g.gov.UpdatePaymentAmounts(r.Context(), *p)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.syncContract(r.Context(), updated.ContractID)
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) AdvancePayment(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "payments.update") {
		return
	}
	p, err := g.gov.GetPayment(r.Context(), pathSegmentAfter(r, "payments"))
	if g.handleErr(w, err) {
		return
	}
	var in models.WorkflowActionInput
	_ = decodeJSON(r, &in)
	who, ok := g.approver(w, r, in.By)
	if !ok {
		return
	}
	fromStage := p.Stage
	_, authorized, paid, aerr := p.Advance(who, nowStamp())
	if writeStageErr(w, aerr, "payment already fully processed") {
		return
	}
	// The stage advance and the events it triggers commit together. The
	// authorization stage is what instructs finance to book the payable, so a
	// request that advanced the stage but failed to record that instruction
	// would leave a payment authorized here and invisible there — with nothing
	// to reconcile from, because contracts believes it is done.
	var updated *models.GovPayment
	err = g.gov.InTx(r.Context(), func(ctx context.Context) error {
		u, uerr := g.gov.UpdatePayment(ctx, *p, fromStage)
		if uerr != nil {
			return uerr
		}
		updated = u
		if g.events == nil || !(authorized || paid) {
			return nil
		}
		var contractor, number, department, pmProjectID, mainCurrency, partyID string
		currency := updated.Currency
		if c, cerr := g.gov.GetContract(ctx, updated.ContractID); cerr == nil {
			contractor, number = c.Contractor, c.Number
			mainCurrency = c.MainCurrency()
			department, pmProjectID = c.Department, c.PMProjectID
			// The payment's own currency. A payment line priced in a currency
			// a variation added is booked in that currency, not the main one;
			// without any currency finance booked every payable as UGX.
			currency = c.EffectiveCurrency(updated.Currency)
			partyID = g.contractorPartyID(ctx, c.ContractorID)
		}
		currency = contractCurrency(currency)
		if authorized {
			if perr := g.events.PublishCommercialTx(ctx, "contracts.payment.authorized", map[string]any{
				"paymentId": updated.ID, "contractId": updated.ContractID, "contractNumber": number,
				"contractor": contractor, "milestoneId": updated.MilestoneID,
				"amount": updated.Amount, "payable": updated.Payable, "retention": updated.Retention,
				// retention as an explicit trio so finance need not infer it:
				// retentionAmount + netAmount == amount, always.
				"retentionPercent": updated.Retention, "retentionAmount": updated.RetentionAmount(),
				"netAmount": updated.Payable,
				"currency":  currency, "contractCurrency": mainCurrency, // "" when the contract could not be read
				"department": department, "pmProjectId": pmProjectID,
				"partyId": partyID,
			}, updated.ID); perr != nil {
				return perr
			}
		}
		if paid {
			if perr := g.events.PublishCommercialTx(ctx, "contracts.payment.paid", map[string]any{
				"paymentId": updated.ID, "contractId": updated.ContractID, "contractNumber": number,
				"contractor": contractor, "milestoneId": updated.MilestoneID, "payable": updated.Payable,
				"retentionPercent": updated.Retention, "retentionAmount": updated.RetentionAmount(),
				"netAmount": updated.Payable,
				"currency":  currency, "contractCurrency": mainCurrency, // "" when the contract could not be read
				"department": department, "pmProjectId": pmProjectID,
				"partyId": partyID,
			}, updated.ID); perr != nil {
				return perr
			}
		}
		return nil
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	if paid {
		if ms, err := g.gov.GetMilestone(r.Context(), updated.MilestoneID); err == nil {
			ms.Status = models.MSPaid
			_, _ = g.gov.UpdateMilestone(r.Context(), *ms)
		}
	}
	if authorized {
		g.postContractSystem(updated.ContractID, "Payment authorized (by "+who.StoredName()+")")
	}
	if paid {
		g.postContractSystem(updated.ContractID, "Payment marked paid")
	}
	g.syncContract(r.Context(), updated.ContractID)
	g.notifyPayment(r.Context(), *updated)
	views.JSON(w, http.StatusOK, updated)
}

// ----- Variations -----

func (g *GovernanceController) ListVariations(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.read") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	list, err := g.gov.ListVariations(r.Context(), c.ID)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// ListAllVariations returns variations across all contracts, filterable by
// ?contractId= and ?status= — the variations approval queue.
func (g *GovernanceController) ListAllVariations(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.read") {
		return
	}
	list, err := g.gov.ListAllVariations(r.Context(),
		strings.TrimSpace(r.URL.Query().Get("contractId")),
		strings.TrimSpace(r.URL.Query().Get("status")))
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// GetVariation returns a single variation by id.
func (g *GovernanceController) GetVariation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.read") {
		return
	}
	v, err := g.gov.GetVariation(r.Context(), pathSegmentAfter(r, "variations"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, v)
}

func (g *GovernanceController) CreateVariation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.create") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	var in models.CreateVariationInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		views.Error(w, http.StatusBadRequest, "title is required")
		return
	}
	cur, ok := models.NormalizeCurrency(in.Currency)
	if !ok || !models.ValidRate(in.ExchangeRate) {
		views.Error(w, http.StatusBadRequest, "currency must be a three-letter code and exchangeRate zero or more")
		return
	}
	g.gov.RefreshChains(r.Context())
	v := models.NewVariation(models.NewGovID("GVAR"), c.ID, strings.TrimSpace(in.Number), strings.TrimSpace(in.Title),
		in.Amount, in.ExtensionDays, in.Description, in.Reason, in.Impact, g.raiser(r), nowStamp())
	v.Currency, v.ExchangeRate = variationRate(*c, cur, in.ExchangeRate)
	created, err := g.gov.CreateVariation(r.Context(), v)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.notifyVariation(r.Context(), *created)
	views.JSON(w, http.StatusCreated, created)
}

// AdvanceVariation records the next approval. On full approval the contract
// value is adjusted and an event is emitted.
func (g *GovernanceController) AdvanceVariation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.update") {
		return
	}
	v, err := g.gov.GetVariation(r.Context(), pathSegmentAfter(r, "variations"))
	if g.handleErr(w, err) {
		return
	}
	var in models.WorkflowActionInput
	_ = decodeJSON(r, &in)
	who, ok := g.approver(w, r, in.By)
	if !ok {
		return
	}
	fromStage := v.Stage
	approved, aerr := v.Advance(who, nowStamp())
	if writeStageErr(w, aerr, "variation is not pending") {
		return
	}
	// The final signature, the contract's new value and end date, and the event
	// that announces them commit together, and only for the caller whose
	// signature moved the stage. Separately, eight clicks on one variation
	// added its amount and its extra days up to eight times over.
	var updated *models.GovVariation
	newEnd := ""
	err = g.gov.InTx(r.Context(), func(ctx context.Context) error {
		u, uerr := g.gov.UpdateVariation(ctx, *v, fromStage)
		if uerr != nil {
			return uerr
		}
		updated = u
		if !approved {
			return nil
		}
		newEnd, uerr = g.applyVariation(ctx, *u)
		return uerr
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	if approved {
		// Value or end date moved: copies of the contract follow.
		g.syncContract(r.Context(), updated.ContractID)
		msg := "Variation " + strings.TrimSpace(updated.Number) + " approved"
		if newEnd != "" {
			msg += "; end date moved to " + newEnd
		}
		g.postContractSystem(updated.ContractID, msg)
	}
	if approved {
		g.notifyGovDecision(r.Context(), "Variation "+strings.TrimSpace(updated.Number), updated.ID, "approved", "", g.contractOf(r.Context(), updated.ContractID))
	} else {
		g.notifyVariation(r.Context(), *updated)
	}
	views.JSON(w, http.StatusOK, updated)
}

// applyVariation moves the contract by a fully approved variation and queues
// the event, on the transaction on ctx. It returns the contract's new end date,
// or "" when the variation did not move it.
func (g *GovernanceController) applyVariation(ctx context.Context, v models.GovVariation) (string, error) {
	c, err := g.gov.GetContract(ctx, v.ContractID)
	if err != nil {
		return "", err
	}
	// A variation in the contract's main currency moves `value`; one in
	// another currency adds to the contract's value in that currency.
	cur := c.EffectiveCurrency(v.Currency)
	if v.Amount != 0 {
		if cur == c.MainCurrency() {
			err = g.gov.AddContractValue(ctx, v.ContractID, v.Amount)
		} else {
			err = g.gov.AddContractOtherValue(ctx, v.ContractID, cur, v.Amount)
		}
		if err != nil {
			return "", err
		}
	}
	// An approved time extension moves the contract's end date, as an
	// approved value change moves its value.
	newEnd := ""
	if v.ExtensionDays != 0 {
		if newEnd, err = g.gov.ExtendContractEnd(ctx, v.ContractID, v.ExtensionDays); err != nil {
			return "", err
		}
	}
	if g.events == nil {
		return newEnd, nil
	}
	if c, err = g.gov.GetContract(ctx, v.ContractID); err != nil {
		return "", err
	}
	return newEnd, g.events.PublishCommercialTx(ctx, "contracts.variation.approved", map[string]any{
		"variationId": v.ID, "contractId": v.ContractID, "number": v.Number,
		"amount": v.Amount, "extensionDays": v.ExtensionDays, "endDate": newEnd,
		"contractNumber": c.Number,
		// currency is the variation's, since the amount is in it; the
		// contract's own currency and values travel alongside.
		"currency": cur, "exchangeRate": v.ExchangeRate,
		"contractCurrency": c.MainCurrency(), "pmProjectId": c.PMProjectID,
		"contractValue": c.Value, "contractOtherValues": otherValuesOrEmpty(c.OtherValues),
	}, v.ID)
}

// notifyWaiting tells whoever holds the step a record now sits on that it needs
// them. Each step has its own address list, so a team hears only about its own;
// a list nobody has filled in falls back to the shared one. The manager of the
// contract it is on (c, nil when there is none) is told too.
//
// Best effort, like notifyGovDecision: the change is already saved.
func (g *GovernanceController) notifyWaiting(ctx context.Context, chain, recorded string, stage int, what, detail, id string, c *models.GovContract) {
	if g.events == nil {
		return
	}
	desk, ok := models.WaitingDesk(chain, recorded, stage)
	if !ok {
		return
	}
	step := desk.Label
	if step == "" {
		step = desk.Desk
	}
	ask := "It is waiting for " + step + "."
	if chain == models.ChainGovPayment && desk.Desk == models.PaymentPaidDesk {
		ask = "It has been authorised and is waiting to be marked as paid."
	}
	body := strings.TrimSpace(what + detail + ". " + ask)
	g.events.PublishAlertTo(ctx, "", desk.Audience(), events.DefaultNotifyRecipient(), "approval.pending", map[string]string{
		"Title": what + " needs you: " + step,
		"Body":  body,
	}, id)
	// The manager is told where it is, not asked to sign: that is the step's.
	g.tellManager(ctx, c, "approval.pending", map[string]string{
		"Title": what + " is waiting for approval: " + step,
		"Body":  body,
	}, id)
}

// notifyGovDecision reports the outcome of a record that has finished its
// approval: to its requester when that is an address, else to the shared
// approvals list.
//
// preferred is the record's requester when it is an addressable one. That case
// deliberately sends NO audience: an audience resolves to whoever an admin has
// put on the approvals desk, which is right for a desk notification and wrong
// for one aimed at a named person. Only the desk fallback is routable.
//
// Best effort: the decision is committed and must not fail on a notification
// problem.
func (g *GovernanceController) notifyGovDecision(ctx context.Context, what, id, outcome, preferred string, c *models.GovContract) {
	if g.events == nil {
		return
	}
	// Requester is free text — a name on most records, an address on some.
	// Only route to it when it is actually addressable.
	recipient, audience := events.DefaultNotifyRecipient(), models.ApprovalsAudience
	if strings.Contains(preferred, "@") {
		recipient, audience = strings.TrimSpace(preferred), ""
	}
	vars := map[string]string{
		"Title": what + " " + outcome,
		"Body":  what + " was " + outcome + ".",
	}
	g.events.PublishAlertTo(ctx, "", audience, recipient, "approval.decision", vars, id)
	g.tellManager(ctx, c, "approval.decision", vars, id)
}

// notifyPayment tells the next signer a payment is waiting, or the approvals
// list that it is paid.
func (g *GovernanceController) notifyPayment(ctx context.Context, p models.GovPayment) {
	if g.events == nil {
		return
	}
	what, cur := "Payment", p.Currency
	if ms, err := g.gov.GetMilestone(ctx, p.MilestoneID); err == nil && strings.TrimSpace(ms.Name) != "" {
		what += " \"" + strings.TrimSpace(ms.Name) + "\""
	}
	detail := ""
	c, err := g.gov.GetContract(ctx, p.ContractID)
	if err == nil {
		cur = c.EffectiveCurrency(p.Currency)
		detail = " on contract " + c.Number
	}
	if _, waiting := models.WaitingDesk(models.ChainGovPayment, p.ChainKey, p.Stage); !waiting {
		g.notifyGovDecision(ctx, what+detail, p.ID, "marked as paid", "", c)
		return
	}
	detail += ", " + amountIn(cur, p.Payable)
	g.notifyWaiting(ctx, models.ChainGovPayment, p.ChainKey, p.Stage, what, detail, p.ID, c)
}

// notifyVariation tells the next signer a variation is waiting.
func (g *GovernanceController) notifyVariation(ctx context.Context, v models.GovVariation) {
	if g.events == nil {
		return
	}
	detail := " (" + strings.TrimSpace(v.Title) + ")"
	c, err := g.gov.GetContract(ctx, v.ContractID)
	if err == nil {
		detail += " on contract " + c.Number
		if v.Amount != 0 {
			detail += ", " + amountIn(c.EffectiveCurrency(v.Currency), v.Amount)
		}
	}
	g.notifyWaiting(ctx, models.ChainGovVariation, v.ChainKey, v.Stage, "Variation "+strings.TrimSpace(v.Number), detail, v.ID, c)
}

// notifyRequisition tells the next signer a request is waiting.
func (g *GovernanceController) notifyRequisition(ctx context.Context, rq models.GovRequisition) {
	g.notifyWaiting(ctx, models.ChainGovRequisition, rq.ChainKey, rq.Stage, "Request "+strings.TrimSpace(rq.No),
		" ("+strings.TrimSpace(rq.Title)+"), "+amountIn(models.BaseCurrency, rq.Estimate), rq.ID, nil)
}

// amountIn writes an amount as people read it: "UGX 1,250,000".
func amountIn(cur string, n int64) string {
	s := strconv.FormatInt(n, 10)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return contractCurrency(cur) + " " + sign + s
}

// PatchVariation corrects a variation's own description.
//
// There was no way to fix a typo in a variation once raised: the only write
// verbs were advance and reject, so the app offered an edit form whose save
// could only 405. Correcting the text is not the same act as approving it, and
// this deliberately cannot touch status, stage or approvals.
//
// Two limits, both because an approval is an approval of something specific:
// a variation that has left Pending is finished, and the amount and time
// extension — the two figures an approver actually weighed — are frozen once
// anyone beyond the raiser has signed.
func (g *GovernanceController) PatchVariation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.update") {
		return
	}
	v, err := g.gov.GetVariation(r.Context(), pathSegmentAfter(r, "variations"))
	if g.handleErr(w, err) {
		return
	}
	if v.Status != "Pending" {
		views.Error(w, http.StatusConflict, "this variation is "+strings.ToLower(v.Status)+" and can no longer be edited")
		return
	}
	var p models.GovVariationPatch
	if err := decodeJSON(r, &p); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// Stage 1 means only the raiser's own auto-approval is recorded.
	frozen := v.Stage > 1
	if frozen {
		if (p.Amount != nil && *p.Amount != v.Amount) ||
			(p.ExtensionDays != nil && *p.ExtensionDays != v.ExtensionDays) ||
			(p.Currency != nil && !strings.EqualFold(strings.TrimSpace(*p.Currency), v.Currency)) ||
			(p.ExchangeRate != nil && *p.ExchangeRate != v.ExchangeRate) {
			views.Error(w, http.StatusConflict,
				"amount, currency, exchangeRate and extensionDays are fixed once an approver has signed — reject and raise a new variation")
			return
		}
	}
	if p.Currency != nil || p.ExchangeRate != nil {
		cur, rate := v.Currency, v.ExchangeRate
		if p.Currency != nil {
			c2, ok := models.NormalizeCurrency(*p.Currency)
			if !ok {
				views.Error(w, http.StatusBadRequest, "currency must be a three-letter code")
				return
			}
			cur = c2
		}
		if p.ExchangeRate != nil {
			if !models.ValidRate(*p.ExchangeRate) {
				views.Error(w, http.StatusBadRequest, "exchangeRate must be zero or more")
				return
			}
			rate = *p.ExchangeRate
		}
		c, err := g.gov.GetContract(r.Context(), v.ContractID)
		if g.handleErr(w, err) {
			return
		}
		v.Currency, v.ExchangeRate = variationRate(*c, cur, rate)
	}
	if p.Number != nil {
		if strings.TrimSpace(*p.Number) == "" {
			views.Error(w, http.StatusBadRequest, "number is required")
			return
		}
		v.Number = strings.TrimSpace(*p.Number)
	}
	if p.Title != nil {
		if strings.TrimSpace(*p.Title) == "" {
			views.Error(w, http.StatusBadRequest, "title is required")
			return
		}
		v.Title = strings.TrimSpace(*p.Title)
	}
	if p.Amount != nil {
		v.Amount = *p.Amount
	}
	if p.ExtensionDays != nil {
		v.ExtensionDays = *p.ExtensionDays
	}
	if p.Description != nil {
		v.Description = *p.Description
	}
	if p.Reason != nil {
		v.Reason = *p.Reason
	}
	if p.Impact != nil {
		v.Impact = *p.Impact
	}
	updated, err := g.gov.UpdateVariationDetails(r.Context(), *v)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) RejectVariation(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "variations.update") {
		return
	}
	v, err := g.gov.GetVariation(r.Context(), pathSegmentAfter(r, "variations"))
	if g.handleErr(w, err) {
		return
	}
	var in models.WorkflowActionInput
	_ = decodeJSON(r, &in)
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		views.Error(w, http.StatusBadRequest, "a reason is required to reject a variation")
		return
	}
	who, ok := g.approver(w, r, in.By)
	if !ok {
		return
	}
	fromStage := v.Stage
	if writeStageErr(w, v.Reject(who, nowStamp(), reason), "variation is not pending") {
		return
	}
	updated, err := g.gov.UpdateVariation(r.Context(), *v, fromStage)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.notifyGovDecision(r.Context(), "Variation "+strings.TrimSpace(updated.Number),
		updated.ID, "rejected", "", g.contractOf(r.Context(), updated.ContractID))
	g.postContractSystem(updated.ContractID,
		"Variation "+strings.TrimSpace(updated.Number)+" rejected: "+reason)
	views.JSON(w, http.StatusOK, updated)
}

// contractCurrency is the currency a contract's money is in; contracts saved
// before currency existed are shillings.
func contractCurrency(c string) string {
	if c = strings.TrimSpace(c); c != "" {
		return c
	}
	return "UGX"
}

// contractorPartyID is the supplier party a contractor is linked to, or "".
func (g *GovernanceController) contractorPartyID(ctx context.Context, contractorID string) string {
	if strings.TrimSpace(contractorID) == "" {
		return ""
	}
	ct, err := g.gov.GetContractor(ctx, contractorID)
	if err != nil || ct == nil {
		return ""
	}
	return ct.PartyID
}

// variationRate resolves a variation's currency and rate: blank is the
// contract's main currency, the base currency is always 1, and a variation in
// the main currency with no rate of its own takes the contract's.
func variationRate(c models.GovContract, cur string, rate float64) (string, float64) {
	cur = c.EffectiveCurrency(cur)
	switch {
	case cur == models.BaseCurrency:
		rate = 1
	case rate == 0 && cur == c.MainCurrency():
		rate = c.ExchangeRate
	}
	return cur, rate
}
