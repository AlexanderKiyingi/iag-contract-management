package models

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
)

// The request flow: who may do what at each stage, as the ERP monolith has it
// (iag-erp-api internal/httpapi/approval_chain.go, admin_approval_override.go,
// internal/approvalchain). A request's place in its chain is read from its
// status string; the stored chain (a pinned version) says which desks there
// are, who holds them and what status each leaves behind.
//
//   - approve: the desk holder moves the request on. A senior approver (a
//     holder of a later desk) may sign while earlier skippable desks are still
//     waiting: those desks are skipped and recorded. An administrator may act
//     on any desk; the step is recorded as an override.
//   - reject: the desk holder ends it (Rejected), with a reason. Never at the
//     payment desk: after the CEO, Finance only confirms payment.
//   - amend: the desk holder, the requester or an administrator returns it one
//     step (to the requester from the first desk), with a reason, clearing the
//     sign-off they undo. A raised amount returns it to the first desk. A
//     rejected request is reopened to the requester.
//   - pay: Finance confirms payment; the request is Paid. With no amount it
//     settles without a payment.
//   - segregation of duties holds for everyone, administrators included: nobody
//     approves or rejects a request they raised, and nobody signs two desks of
//     one request (except a senior approval over desks it skipped).

// RequestFlow is a request resolved against its chain: the desks of the version
// it is pinned to.
type RequestFlow struct {
	// Key is the engine key the request walks (pinned: "request.general@2").
	Key       string
	Chain     *approvalchain.Chain
	Engine    *approvalchain.Engine
	Skippable map[string]bool
}

func (f RequestFlow) deskIndex(key string) int {
	for i, d := range f.Chain.Desks {
		if string(d.Key) == key {
			return i
		}
	}
	return -1
}

// RequestInputError is a request the caller got wrong: 400.
type RequestInputError struct{ Msg string }

func (e *RequestInputError) Error() string { return e.Msg }

// RequestForbiddenError is a refusal for who the caller is: 403.
type RequestForbiddenError struct{ Msg string }

func (e *RequestForbiddenError) Error() string { return e.Msg }

func inputErr(format string, a ...any) error {
	return &RequestInputError{Msg: fmt.Sprintf(format, a...)}
}
func forbiddenErr(format string, a ...any) error {
	return &RequestForbiddenError{Msg: fmt.Sprintf(format, a...)}
}
func refusedErr(format string, a ...any) error {
	return &RefusedError{Msg: fmt.Sprintf(format, a...)}
}

// RequestActionInput is the body of every request verb. Fields a verb does not
// use are ignored by it, not rejected.
type RequestActionInput struct {
	// Comment is the approval comment, or the reason for a rejection, return or
	// cancellation. Reason is accepted as a synonym.
	Comment string `json:"comment"`
	Reason  string `json:"reason"`
	// Amount revises the request's amount. On approve it sends the request back
	// to the previous step with the comment, as the monolith does.
	Amount *float64 `json:"amount"`
	// PaymentReference is how Finance identifies the payment it made (pay).
	PaymentReference string `json:"paymentReference"`
	// Date is the hand-over date for issue and return (YYYY-MM-DD; today when
	// blank).
	Date string `json:"date"`
}

func (in RequestActionInput) text() string {
	if c := strings.TrimSpace(in.Comment); c != "" {
		return c
	}
	return strings.TrimSpace(in.Reason)
}

// ---- who is who ----

// requesterID is the identity compared for maker-checker: the stable id when
// the platform recorded one, else the name the monolith recorded.
func (r GovRequest) requesterID() string {
	if r.CreatedByID != "" {
		return r.CreatedByID
	}
	return r.CreatedBy
}

// madeBy reports whether a raised this request.
func (r GovRequest) madeBy(a GovActor) bool {
	if r.CreatedByID != "" {
		for _, id := range []string{a.ID, a.Email, a.UserID} {
			if id != "" && strings.EqualFold(id, r.CreatedByID) {
				return true
			}
		}
		return false
	}
	return a.Matches(r.CreatedBy)
}

// ownedBy is madeBy, or, for a row copied in with no creator identity, the
// person named as the requester (the monolith's legacy owner fields).
func (r GovRequest) ownedBy(a GovActor) bool {
	if r.madeBy(a) {
		return true
	}
	return r.CreatedByID == "" && strings.TrimSpace(r.CreatedBy) == "" && a.Matches(r.RequestedBy)
}

type reqSigner struct {
	desk string
	name string
	id   string
}

func (s reqSigner) is(a GovActor) bool {
	if s.id != "" {
		for _, id := range []string{a.ID, a.Email, a.UserID} {
			if id != "" && strings.EqualFold(id, s.id) {
				return true
			}
		}
		return false
	}
	return a.Matches(s.name)
}

// signers are the approvals standing on the request: the step log's, plus
// sign-off columns the loader filled for desks the log knows nothing about.
func (r GovRequest) signers(steps []RequestStep) []reqSigner {
	var out []reqSigner
	seen := map[string]bool{}
	for _, s := range steps {
		if (s.Action == ReqActApprove || s.Action == ReqActPay) && s.Standing {
			out = append(out, reqSigner{desk: s.Desk, name: s.By, id: s.ByID})
			seen[s.Desk] = true
		}
	}
	col := map[string]*string{
		"pm": r.ApprovedByPM, "gm": r.ApprovedByGM,
		RequestDeskAccounts: r.ApprovedByAccounts, RequestDeskCSOO: r.ApprovedByCSOO,
		RequestDeskCFO: r.ApprovedByCFO, RequestDeskCEO: r.ApprovedByCEO, RequestDeskFinance: r.PaidBy,
	}
	for _, k := range []string{"pm", "gm", RequestDeskAccounts, RequestDeskCSOO, RequestDeskCFO, RequestDeskCEO, RequestDeskFinance} {
		if p := col[k]; p != nil && strings.TrimSpace(*p) != "" && !seen[k] {
			out = append(out, reqSigner{desk: k, name: *p})
		}
	}
	return out
}

// holdsDesk reports whether a may act on desk: by group or role pattern and the
// desk's permission, or as an administrator. override is true when an
// administrator acts on a desk their roles do not hold.
func holdsDesk(d approvalchain.Desk, a GovActor) (held, override bool, err error) {
	_, byRole := d.MatchedRole(a.engineActor())
	permOK := d.RequiredPerm == "" || a.HasPerm == nil || a.HasPerm(d.RequiredPerm)
	if a.Admin {
		return true, !byRole, nil
	}
	if !byRole {
		return false, false, &StageForbiddenError{Chain: "request", Stage: d.Label, Perm: d.RequiredPerm,
			Patterns: d.RolePatterns, RoleDenied: true}
	}
	if !permOK {
		return false, false, &StageForbiddenError{Chain: "request", Stage: d.Label, Perm: d.RequiredPerm}
	}
	return true, false, nil
}

func (r GovRequest) makerChecker(a GovActor) error {
	if r.madeBy(a) {
		return forbiddenErr("Maker–checker: you cannot approve a request you created.")
	}
	return nil
}

// repeatBlock refuses an actor who already signed a desk of this request.
// ignoreThrough, when >= 0, ignores signatures on desks up to and including
// that index (a senior approval over the desks it skips) and legacy desks.
func (r GovRequest) repeatBlock(f RequestFlow, a GovActor, steps []RequestStep, ignoreThrough int) error {
	for _, s := range r.signers(steps) {
		idx := f.deskIndex(s.desk)
		if ignoreThrough >= 0 && idx <= ignoreThrough {
			continue
		}
		if s.is(a) {
			label := s.desk
			if idx >= 0 {
				label = f.Chain.Desks[idx].Label
			}
			return forbiddenErr("Segregation of duties: you already approved the %s step of this request. Another person must approve this step.", label)
		}
	}
	return nil
}

func (r GovRequest) hist(f RequestFlow, steps []RequestStep, ignoreThrough int) []approvalchain.Step {
	var out []approvalchain.Step
	for _, s := range r.signers(steps) {
		if ignoreThrough >= 0 && f.deskIndex(s.desk) <= ignoreThrough {
			continue
		}
		who := s.id
		if who == "" {
			who = s.name
		}
		out = append(out, approvalchain.Step{Desk: approvalchain.DeskKey(s.desk), Action: approvalchain.ActionAdvance, Actor: who})
	}
	return out
}

func (r GovRequest) engineState(f RequestFlow, desk int, hist []approvalchain.Step) approvalchain.State {
	return approvalchain.State{
		ChainKey: f.Key, Status: approvalchain.StatusInFlight, Desk: f.Chain.Desks[desk].Key, StageIndex: desk,
		Amount: r.AmountValue(), Requester: r.requesterID(), History: hist,
	}
}

func (r GovRequest) step(action, from, to string, a GovActor, desk *approvalchain.Desk, comment string, override bool, now time.Time) RequestStep {
	s := RequestStep{Action: action, By: a.StoredName(), ByID: a.ID, Comment: comment, Override: override,
		FromStatus: from, ToStatus: to, At: now}
	if desk != nil {
		s.Desk, s.DeskLabel = string(desk.Key), desk.Label
		if role, ok := desk.MatchedRole(a.engineActor()); ok {
			s.ByRole = role
		}
	}
	return s
}

// notDeskError says why a request is not on a desk.
func notDeskError(chain *approvalchain.Chain, status string, pos RequestPos, verb string) error {
	switch pos.Phase {
	case PhaseRequestor:
		return refusedErr("The requester must submit the request first (Draft → Submitted).")
	case PhaseDone:
		return refusedErr("This request is already %s.", strings.ToLower(chain.Terminal()))
	case PhaseRejected:
		return refusedErr("This request was rejected.")
	case PhaseCancelled:
		return refusedErr("This request was cancelled.")
	}
	return refusedErr("The status %q is not part of the approval chain, so it cannot be %s.", status, verb)
}

func sameAmount(a *float64, b float64) bool {
	cur := 0.0
	if a != nil {
		cur = *a
	}
	return math.Round(cur*100) == math.Round(b*100)
}

func validAmount(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return inputErr("Enter a valid amount (0 or greater).")
	}
	return nil
}

func (r *GovRequest) reviseAmount(v float64, now time.Time) {
	if r.OriginalAmount == nil {
		if r.Amount != nil {
			c := *r.Amount
			r.OriginalAmount = &c
		} else {
			n := v
			r.OriginalAmount = &n
		}
	}
	n := v
	r.Amount = &n
	r.PlatformEditedAt = &now
}

func (r *GovRequest) stampOverride(by string, desk approvalchain.Desk, action string, now time.Time) {
	t := now
	step := desk.Label
	r.AdminOverrideBy, r.AdminOverrideStep, r.AdminOverrideAction, r.AdminOverrideAt = &by, &step, &action, &t
}

// ---- submit ----

// Submit sends a Draft (or a request Returned for Amendment) to its first desk.
func (r *GovRequest) Submit(f RequestFlow, a GovActor, now time.Time) (RequestStep, error) {
	pos := RequestPosition(f.Chain, r.Status)
	if pos.Phase != PhaseRequestor {
		return RequestStep{}, refusedErr("This request has already been submitted (status %s).", r.Status)
	}
	if !a.Admin && !r.ownedBy(a) {
		return RequestStep{}, forbiddenErr("Only the person who raised this request can submit it.")
	}
	if strings.TrimSpace(r.Subject) == "" {
		return RequestStep{}, inputErr("Give the request a subject before submitting it.")
	}
	first := f.Chain.Desks[0]
	from := r.Status
	r.Status = ReqStatusSubmitted
	t := now
	r.SubmittedAt = &t
	r.PlatformEditedAt = &t
	return r.step(ReqActSubmit, from, r.Status, a, &first, "", a.Admin && !r.ownedBy(a), now), nil
}

// ---- approve ----

// Approve moves the request past the desk it waits on, or, for a holder of a
// later desk, past the skippable desks in between as well.
func (r *GovRequest) Approve(f RequestFlow, a GovActor, in RequestActionInput, steps []RequestStep, now time.Time) (RequestStep, error) {
	pos := RequestPosition(f.Chain, r.Status)
	if pos.Phase != PhaseDesk {
		return RequestStep{}, notDeskError(f.Chain, r.Status, pos, "approved")
	}
	desks := f.Chain.Desks
	cur := pos.Desk
	if string(desks[cur].Key) == RequestDeskFinance {
		return RequestStep{}, inputErr("This request is waiting for payment: Finance confirms it with the pay action.")
	}
	held, override, herr := holdsDesk(desks[cur], a)
	gate := cur
	var skipped []string
	if !held {
		gate = -1
		for j := len(desks) - 1; j > cur; j-- {
			if string(desks[j].Key) == RequestDeskFinance {
				continue
			}
			clear := true
			for k := cur; k < j; k++ {
				if !f.Skippable[string(desks[k].Key)] {
					clear = false
					break
				}
			}
			if !clear {
				continue
			}
			if h, _, _ := holdsDesk(desks[j], a); h {
				gate = j
				break
			}
		}
		if gate < 0 {
			return RequestStep{}, herr
		}
		for k := cur; k < gate; k++ {
			skipped = append(skipped, desks[k].Label)
		}
		override = false
	}
	if err := r.makerChecker(a); err != nil {
		return RequestStep{}, err
	}
	ignore := -1
	if len(skipped) > 0 {
		ignore = gate
	}
	if err := r.repeatBlock(f, a, steps, ignore); err != nil {
		return RequestStep{}, err
	}
	// An amount changed at an approver's desk is not an approval of the old
	// figure: it goes back to the previous step with the reason.
	if in.Amount != nil {
		if err := validAmount(*in.Amount); err != nil {
			return RequestStep{}, err
		}
		if !sameAmount(r.Amount, *in.Amount) {
			if in.text() == "" {
				return RequestStep{}, inputErr("Add a comment explaining the amount change. The request will be sent back to the previous user.")
			}
			return r.returnBack(f, a, in, pos, *in.Amount, true, false, now)
		}
	}
	out, err := f.Engine.Advance(r.engineState(f, gate, r.hist(f, steps, ignore)), a.engineActor(), in.text())
	if err != nil {
		return RequestStep{}, translateRequestErr(desks[gate], err)
	}
	from := r.Status
	if out.Status == approvalchain.StatusApproved {
		r.Status = f.Chain.Terminal()
	} else {
		r.Status = desks[gate].PassedStatus()
	}
	r.stampColumn(string(desks[gate].Key), a.StoredName(), now)
	t := now
	r.PlatformEditedAt = &t
	st := r.step(ReqActApprove, from, r.Status, a, &desks[gate], in.text(), override, now)
	st.Standing = true
	if len(skipped) > 0 {
		names := strings.Join(skipped, ", ")
		by, byStep := a.StoredName(), desks[gate].Label
		r.SkippedSteps, r.SkippedBy, r.SkippedByStep, r.SkippedAt = names, &by, &byStep, &t
		st.Skipped = names
	} else if override {
		r.stampOverride(a.StoredName(), desks[cur], "approve", now)
	}
	return st, nil
}

// ---- pay ----

// Pay is Finance confirming payment at the payment desk. A request with no
// amount settles without a payment.
func (r *GovRequest) Pay(f RequestFlow, a GovActor, in RequestActionInput, steps []RequestStep, now time.Time) (RequestStep, error) {
	pos := RequestPosition(f.Chain, r.Status)
	if pos.Phase != PhaseDesk || string(f.Chain.Desks[pos.Desk].Key) != RequestDeskFinance {
		if pos.Phase == PhaseDesk {
			return RequestStep{}, refusedErr("Payment can only be confirmed once every approval is in. This request is waiting on %s.", RequestWaitingOn(f.Chain, r.Status))
		}
		return RequestStep{}, notDeskError(f.Chain, r.Status, pos, "paid")
	}
	desk := f.Chain.Desks[pos.Desk]
	_, override, herr := holdsDesk(desk, a)
	if herr != nil {
		return RequestStep{}, herr
	}
	if in.Amount != nil && !sameAmount(r.Amount, *in.Amount) {
		return RequestStep{}, inputErr("CEO-approved requests cannot be amended or have their amount changed. Confirm payment only.")
	}
	if err := r.makerChecker(a); err != nil {
		return RequestStep{}, err
	}
	if err := r.repeatBlock(f, a, steps, -1); err != nil {
		return RequestStep{}, err
	}
	ref := strings.TrimSpace(in.PaymentReference)
	if r.HasMoney() && ref == "" {
		return RequestStep{}, inputErr("Enter the payment reference: this request carries an amount, so the payment Finance made must be identified.")
	}
	out, err := f.Engine.Advance(r.engineState(f, pos.Desk, r.hist(f, steps, -1)), a.engineActor(), in.text())
	if err != nil {
		return RequestStep{}, translateRequestErr(desk, err)
	}
	from := r.Status
	if out.Status == approvalchain.StatusApproved {
		r.Status = f.Chain.Terminal()
	} else {
		r.Status = desk.PassedStatus()
	}
	r.stampColumn(RequestDeskFinance, a.StoredName(), now)
	r.PaymentReference = ref
	r.SettledWithoutPayment = !r.HasMoney()
	t := now
	r.PlatformEditedAt = &t
	if override {
		r.stampOverride(a.StoredName(), desk, "approve", now)
	}
	st := r.step(ReqActPay, from, r.Status, a, &desk, in.text(), override, now)
	st.Standing = true
	return st, nil
}

// ---- reject ----

// Reject ends the request at the desk it waits on. A reason is required.
func (r *GovRequest) Reject(f RequestFlow, a GovActor, in RequestActionInput, steps []RequestStep, now time.Time) (RequestStep, error) {
	pos := RequestPosition(f.Chain, r.Status)
	if pos.Phase != PhaseDesk {
		return RequestStep{}, notDeskError(f.Chain, r.Status, pos, "rejected")
	}
	desk := f.Chain.Desks[pos.Desk]
	if string(desk.Key) == RequestDeskFinance {
		return RequestStep{}, forbiddenErr("Waiting on %s. After CEO approval Finance can only confirm payment; it cannot reject.", RequestWaitingOn(f.Chain, r.Status))
	}
	_, override, herr := holdsDesk(desk, a)
	if herr != nil {
		return RequestStep{}, herr
	}
	reason := in.text()
	if reason == "" {
		return RequestStep{}, inputErr("A reason is required when rejecting a request so the requester knows what went wrong.")
	}
	if err := r.makerChecker(a); err != nil {
		return RequestStep{}, err
	}
	if _, err := f.Engine.Reject(r.engineState(f, pos.Desk, nil), a.engineActor(), reason); err != nil {
		return RequestStep{}, translateRequestErr(desk, err)
	}
	from := r.Status
	r.Status = ReqStatusRejected
	t := now
	by := a.StoredName()
	r.RejectedBy, r.RejectedAt, r.RejectionReason = &by, &t, &reason
	r.PlatformEditedAt = &t
	if override {
		r.stampOverride(by, desk, "reject", now)
	}
	return r.step(ReqActReject, from, r.Status, a, &desk, reason, override, now), nil
}

// ---- amend (return one step) ----

// Amend returns the request one step: to the previous desk's queue, or to the
// requester from the first desk. The desk holder, the requester and an
// administrator may do it while the request is on a desk before the payment
// desk; the requester or an administrator may also reopen a rejected one.
func (r *GovRequest) Amend(f RequestFlow, a GovActor, in RequestActionInput, mayReturnOwn bool, now time.Time) (RequestStep, error) {
	pos := RequestPosition(f.Chain, r.Status)
	switch pos.Phase {
	case PhaseRejected:
		if !a.Admin && !(mayReturnOwn && r.ownedBy(a)) {
			return RequestStep{}, forbiddenErr("Only the requester or an administrator can reopen a rejected request.")
		}
		reason := in.text()
		if reason == "" {
			reason = "Reopening rejected request to correct and resubmit."
		}
		kept := struct {
			by     *string
			at     *time.Time
			reason *string
		}{r.RejectedBy, r.RejectedAt, r.RejectionReason}
		from := r.Status
		r.clearAllApprovals()
		r.RejectedBy, r.RejectedAt, r.RejectionReason = kept.by, kept.at, kept.reason
		r.markAmended(a, reason, "Requestor", now)
		r.Status = ReqStatusReturned
		st := r.step(ReqActAmend, from, r.Status, a, nil, reason, a.Admin && !r.ownedBy(a), now)
		for _, d := range f.Chain.Desks {
			st.Undoes = append(st.Undoes, string(d.Key))
		}
		return st, nil
	case PhaseDesk:
	default:
		return RequestStep{}, notDeskError(f.Chain, r.Status, pos, "returned for amendment")
	}
	desk := f.Chain.Desks[pos.Desk]
	if string(desk.Key) == RequestDeskFinance {
		return RequestStep{}, forbiddenErr("Waiting on %s. After CEO approval Finance can only confirm payment; the request cannot be returned for amendment.", RequestWaitingOn(f.Chain, r.Status))
	}
	held, override, herr := holdsDesk(desk, a)
	byOwner := a.Admin || (mayReturnOwn && r.ownedBy(a))
	if !held && !byOwner {
		return RequestStep{}, herr
	}
	if held && !byOwner {
		if err := r.makerChecker(a); err != nil {
			return RequestStep{}, err
		}
	}
	if in.text() == "" {
		return RequestStep{}, inputErr("A comment is required when returning a request for amendment so the previous user knows what to change.")
	}
	var amount float64
	revised := false
	if in.Amount != nil {
		if err := validAmount(*in.Amount); err != nil {
			return RequestStep{}, err
		}
		if !sameAmount(r.Amount, *in.Amount) {
			amount, revised = *in.Amount, true
		}
	}
	return r.returnBack(f, a, in, pos, amount, revised, held && override, now)
}

// returnBack applies a return for amendment from the desk the request waits on.
// revised says the amount was changed to amount; override that an administrator
// acted on a desk they do not hold.
func (r *GovRequest) returnBack(f RequestFlow, a GovActor, in RequestActionInput, pos RequestPos, amount float64, revised, override bool, now time.Time) (RequestStep, error) {
	desks := f.Chain.Desks
	cur := pos.Desk
	increased := revised && r.AmountValue() < amount
	from := r.Status
	reason := in.text()

	var undone []string
	returnTo := "Requestor"
	switch {
	case cur == 0:
		// First desk: back to the requester.
		r.clearAllApprovals()
		r.Status = ReqStatusReturned
	case increased:
		// A larger figure needs every desk's sign-off again.
		submitted := r.SubmittedAt
		for _, d := range desks {
			undone = append(undone, string(d.Key))
		}
		r.clearAllApprovals()
		r.SubmittedAt = submitted
		r.Status = ReqStatusSubmitted
		returnTo = desks[0].Label
	default:
		prev := desks[cur-1]
		r.clearColumn(string(prev.Key))
		undone = append(undone, string(prev.Key))
		r.Status = StatusWaitingOn(f.Chain, cur-1)
		returnTo = prev.Label
	}
	if cur == 0 {
		for _, d := range desks {
			undone = append(undone, string(d.Key))
		}
	}
	if revised {
		r.reviseAmount(amount, now)
	}
	r.markAmended(a, reason, returnTo, now)
	desk := desks[cur]
	st := r.step(ReqActAmend, from, r.Status, a, &desk, reason, override, now)
	st.Undoes = undone
	return st, nil
}

func (r *GovRequest) markAmended(a GovActor, reason, returnTo string, now time.Time) {
	by, t := a.StoredName(), now
	r.AmendedBy, r.AmendedAt, r.AmendmentReason, r.AmendedReturnTo = &by, &t, reason, returnTo
	r.PlatformEditedAt = &t
}

// ---- cancel ----

// Cancel withdraws the request. The requester or an administrator may, while
// it is with the requester or on a desk before the payment desk.
func (r *GovRequest) Cancel(f RequestFlow, a GovActor, in RequestActionInput, now time.Time) (RequestStep, error) {
	pos := RequestPosition(f.Chain, r.Status)
	var desk *approvalchain.Desk
	switch pos.Phase {
	case PhaseRequestor:
	case PhaseDesk:
		d := f.Chain.Desks[pos.Desk]
		if string(d.Key) == RequestDeskFinance {
			return RequestStep{}, refusedErr("A CEO-approved request cannot be cancelled: Finance confirms payment.")
		}
		desk = &d
	default:
		return RequestStep{}, notDeskError(f.Chain, r.Status, pos, "cancelled")
	}
	if !a.Admin && !r.ownedBy(a) {
		return RequestStep{}, forbiddenErr("Only the person who raised this request can cancel it.")
	}
	override := a.Admin && !r.ownedBy(a)
	if override && in.text() == "" {
		return RequestStep{}, inputErr("A reason is required to cancel someone else's request.")
	}
	from := r.Status
	r.Status = ReqStatusCancelled
	t := now
	r.PlatformEditedAt = &t
	return r.step(ReqActCancel, from, r.Status, a, desk, in.text(), override, now), nil
}

// ---- equipment hand-over ----

// Issue records the equipment or vehicle handed over, after payment.
func (r *GovRequest) Issue(f RequestFlow, a GovActor, in RequestActionInput, now time.Time) (RequestStep, error) {
	if r.ChainBase() != ChainRequestEquipment {
		return RequestStep{}, refusedErr("Only equipment / vehicle requests are issued and returned.")
	}
	if !strings.EqualFold(strings.TrimSpace(r.Status), f.Chain.Terminal()) {
		return RequestStep{}, refusedErr("Equipment can only be issued once the request is %s (it is %s).", f.Chain.Terminal(), r.Status)
	}
	date, err := handoverDate(in.Date, now)
	if err != nil {
		return RequestStep{}, err
	}
	from := r.Status
	r.Status = ReqStatusIssued
	by := a.StoredName()
	r.IssuedOn, r.IssuedBy = date, &by
	t := now
	r.PlatformEditedAt = &t
	return r.step(ReqActIssue, from, r.Status, a, nil, in.text(), false, now), nil
}

// Return records the equipment or vehicle coming back.
func (r *GovRequest) Return(f RequestFlow, a GovActor, in RequestActionInput, now time.Time) (RequestStep, error) {
	if r.ChainBase() != ChainRequestEquipment {
		return RequestStep{}, refusedErr("Only equipment / vehicle requests are issued and returned.")
	}
	if !strings.EqualFold(strings.TrimSpace(r.Status), ReqStatusIssued) {
		return RequestStep{}, refusedErr("Only issued equipment can be returned (this request is %s).", r.Status)
	}
	date, err := handoverDate(in.Date, now)
	if err != nil {
		return RequestStep{}, err
	}
	from := r.Status
	r.Status = ReqStatusEquipReturned
	r.ReturnedOn = date
	t := now
	r.PlatformEditedAt = &t
	return r.step(ReqActReturn, from, r.Status, a, nil, in.text(), false, now), nil
}

func handoverDate(v string, now time.Time) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return now.UTC().Format("2006-01-02"), nil
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return "", inputErr("date must be YYYY-MM-DD")
	}
	return v, nil
}

// ---- create / edit ----

// GovRequestInput is the body of create and edit. Every field is optional on
// edit; create needs a category and a subject.
type GovRequestInput struct {
	Category    *string  `json:"category"`
	Subject     *string  `json:"subject"`
	Department  *string  `json:"department"`
	Description *string  `json:"description"`
	Priority    *string  `json:"priority"`
	Amount      *float64 `json:"amount"`
	Currency    *string  `json:"currency"`
	RequestedBy *string  `json:"requestedBy"`
	Approver    *string  `json:"approver"`
	NeededBy    *string  `json:"neededBy"`
	RequestDate *string  `json:"requestDate"`
	Project     *string  `json:"project"`
	Phase       *string  `json:"phase"`
	Payee       *string  `json:"payee"`
	RequestType *string  `json:"requestType"`
	ReturnOn    *string  `json:"returnOn"`
	Notes       *string  `json:"notes"`
}

func optDate(p *string, name string) (string, bool, error) {
	if p == nil {
		return "", false, nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return "", true, nil
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return "", false, inputErr("%s must be YYYY-MM-DD", name)
	}
	return v, true, nil
}

// apply copies the fields present in in onto r, after validating them.
func (r *GovRequest) apply(in GovRequestInput) error {
	cat := r.Category
	if in.Category != nil {
		c := CanonicalRequestCategory(*in.Category)
		if c == "" {
			return inputErr("category must be %s (other request types belong to other services)", requestCategoryLimitMsg)
		}
		cat = c
	}
	if in.Amount != nil {
		if err := validAmount(*in.Amount); err != nil {
			return err
		}
	}
	cur := r.Currency
	if in.Currency != nil {
		cur = strings.ToUpper(strings.TrimSpace(*in.Currency))
		if len(cur) != 3 {
			return inputErr("currency must be a three-letter code such as UGX")
		}
	}
	dates := map[string]*string{}
	for name, p := range map[string]*string{"neededBy": in.NeededBy, "requestDate": in.RequestDate, "returnOn": in.ReturnOn} {
		v, set, err := optDate(p, name)
		if err != nil {
			return err
		}
		if set {
			vv := v
			dates[name] = &vv
		}
	}
	if in.Subject != nil && strings.TrimSpace(*in.Subject) == "" {
		return inputErr("subject is required")
	}
	r.Category, r.Currency = cat, cur
	set := func(dst *string, p *string) {
		if p != nil {
			*dst = strings.TrimSpace(*p)
		}
	}
	set(&r.Subject, in.Subject)
	set(&r.Department, in.Department)
	set(&r.Description, in.Description)
	set(&r.Priority, in.Priority)
	set(&r.RequestedBy, in.RequestedBy)
	set(&r.Approver, in.Approver)
	set(&r.Project, in.Project)
	set(&r.Phase, in.Phase)
	set(&r.Payee, in.Payee)
	set(&r.RequestType, in.RequestType)
	set(&r.Notes, in.Notes)
	if in.Amount != nil {
		v := *in.Amount
		r.Amount = &v
	}
	if d, ok := dates["neededBy"]; ok {
		r.NeededBy = *d
	}
	if d, ok := dates["requestDate"]; ok {
		r.RequestDate = *d
	}
	if d, ok := dates["returnOn"]; ok {
		r.ReturnOn = *d
	}
	return nil
}

// NewGovRequest builds a Draft raised by a. reference is the next GREQ number;
// chainKey is the version of the category's chain the request is pinned to.
func NewGovRequest(reference, chainKey string, in GovRequestInput, a GovActor, now time.Time) (GovRequest, error) {
	if in.Category == nil || CanonicalRequestCategory(*in.Category) == "" {
		return GovRequest{}, inputErr("category is required: %s", requestCategoryLimitMsg)
	}
	if in.Subject == nil || strings.TrimSpace(*in.Subject) == "" {
		return GovRequest{}, inputErr("subject is required")
	}
	if a.Anonymous() {
		return GovRequest{}, forbiddenErr("your session carries no email or user id, so it cannot raise a request")
	}
	r := GovRequest{
		Reference: reference, Status: ReqStatusDraft, Currency: requestDefaultCurrency,
		CreatedBy: a.StoredName(), CreatedByID: a.ID, ChainKey: chainKey,
		RequestedBy: a.StoredName(), RequestDate: now.UTC().Format("2006-01-02"),
		CreatedAt: now, UpdatedAt: now,
	}
	if err := r.apply(in); err != nil {
		return GovRequest{}, err
	}
	t := now
	r.PlatformEditedAt = &t
	return r, nil
}

// Edit changes a request while it is with the requester (Draft, or Returned for
// Amendment). Past that point its business fields are locked: it moves only
// through the verbs. It reports whether the category moved the request onto
// another chain, so the caller can pin it to that chain.
func (r *GovRequest) Edit(f RequestFlow, a GovActor, in GovRequestInput, now time.Time) (rechain bool, err error) {
	if RequestPosition(f.Chain, r.Status).Phase != PhaseRequestor {
		return false, refusedErr("This request is %s and no longer editable. Return it for amendment to change it.", r.Status)
	}
	if !a.Admin && !r.ownedBy(a) {
		return false, forbiddenErr("Only the person who raised this request can edit it.")
	}
	before := r.ChainBase()
	if err := r.apply(in); err != nil {
		return false, err
	}
	t := now
	r.PlatformEditedAt = &t
	return r.ChainBase() != before, nil
}

// ---- what the caller may do ----

// RequestActions says what the caller can do with a request now.
type RequestActions struct {
	CanEdit    bool `json:"canEdit"`
	CanSubmit  bool `json:"canSubmit"`
	CanApprove bool `json:"canApprove"`
	CanReject  bool `json:"canReject"`
	CanAmend   bool `json:"canAmend"`
	CanCancel  bool `json:"canCancel"`
	CanPay     bool `json:"canPay"`
	CanIssue   bool `json:"canIssue"`
	CanReturn  bool `json:"canReturn"`
	// OnYourDesk: the request waits on a desk the caller holds.
	OnYourDesk    bool   `json:"onYourDesk"`
	ActionLabel   string `json:"actionLabel,omitempty"`
	BlockedReason string `json:"blockedReason,omitempty"`
}

// ActionsFor evaluates each verb against a copy of the request. manage says
// the caller holds contracts.manage_requests (raising, editing, cancelling and
// hand-over need it); the desk verbs need the desk's own permission, checked in
// the verbs themselves.
func (r GovRequest) ActionsFor(f RequestFlow, a GovActor, steps []RequestStep, manage bool, now time.Time) RequestActions {
	var out RequestActions
	ok := func(_ RequestStep, err error) bool { return err == nil }
	if manage {
		c := r
		_, err := c.Edit(f, a, GovRequestInput{}, now)
		out.CanEdit = err == nil
		c = r
		out.CanSubmit = ok(c.Submit(f, a, now))
		c = r
		out.CanCancel = ok(c.Cancel(f, a, RequestActionInput{Comment: "x"}, now))
		c = r
		out.CanIssue = ok(c.Issue(f, a, RequestActionInput{}, now))
		c = r
		out.CanReturn = ok(c.Return(f, a, RequestActionInput{}, now))
	}
	pos := RequestPosition(f.Chain, r.Status)
	c := r
	_, aerr := c.Approve(f, a, RequestActionInput{}, steps, now)
	out.CanApprove = aerr == nil
	c = r
	out.CanReject = ok(c.Reject(f, a, RequestActionInput{Comment: "x"}, steps, now))
	c = r
	out.CanAmend = ok(c.Amend(f, a, RequestActionInput{Comment: "x"}, manage, now))
	c = r
	out.CanPay = ok(c.Pay(f, a, RequestActionInput{PaymentReference: "x"}, steps, now))
	if pos.Phase == PhaseDesk {
		held, _, _ := holdsDesk(f.Chain.Desks[pos.Desk], a)
		out.OnYourDesk = held
		out.ActionLabel = f.Chain.Desks[pos.Desk].Action()
		if out.CanApprove && !held {
			c = r
			if st, err := c.Approve(f, a, RequestActionInput{}, steps, now); err == nil && st.Skipped != "" {
				out.ActionLabel = f.Chain.Desks[f.deskIndex(st.Desk)].Action() + " · skips " + st.Skipped
			}
		}
	}
	var forb *RequestForbiddenError
	var stage *StageForbiddenError
	switch {
	case aerr == nil:
	case errors.As(aerr, &forb):
		out.BlockedReason = forb.Msg
	case errors.As(aerr, &stage) && pos.Phase == PhaseDesk:
		out.BlockedReason = stage.Error()
	}
	return out
}

// translateRequestErr maps an engine refusal on a desk onto this package's
// errors.
func translateRequestErr(desk approvalchain.Desk, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approvalchain.ErrMissingPermission):
		return &StageForbiddenError{Chain: "request", Stage: desk.Label, Perm: desk.RequiredPerm}
	case errors.Is(err, approvalchain.ErrForbidden):
		return &StageForbiddenError{Chain: "request", Stage: desk.Label, Perm: desk.RequiredPerm,
			Patterns: desk.RolePatterns, RoleDenied: true}
	case errors.Is(err, approvalchain.ErrSelfApproval):
		return forbiddenErr("Maker–checker: you cannot approve a request you created.")
	case errors.Is(err, approvalchain.ErrRepeatApprover):
		return forbiddenErr("Segregation of duties: you already approved a step of this request. Another person must approve this step.")
	case errors.Is(err, approvalchain.ErrReasonRequired):
		return inputErr("A reason is required.")
	}
	return refusedErr("This request cannot move: %s", err.Error())
}
