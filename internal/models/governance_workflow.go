package models

import (
	"errors"
	"time"
)

// Governance financial-execution workflows: milestone payments (4-stage) and
// contract variations (4-stage approval). Server-side stage sequencing is the
// integrity the client-only prototype could not enforce.

// ErrWorkflowComplete is returned when an advance is attempted past the end.
var ErrWorkflowComplete = errors.New("workflow already complete")

// ErrSelfSuccession enforces four-eyes: the actor who completed the previous
// stage of a workflow may not also complete the next one. This is the
// segregation-of-duties control the single `<module>.update` permission cannot
// express on its own.
var ErrSelfSuccession = errors.New("segregation of duties: a different approver is required to advance this stage")

// The system-actor exemption now lives in the shared engine, which applies it
// to every chain rather than to these three by hand.

type PaymentStep struct {
	Step string `json:"step"`
	By   string `json:"by,omitempty"`
	// ByID is the signer's stable identity (session email, else user id).
	// `by` stays the display name the UI shows; segregation of duties compares
	// on this. Absent on steps signed before migration 026.
	ByID string `json:"byId,omitempty"`
	Date string `json:"date,omitempty"`
}

type GovPayment struct {
	ID          string `json:"id"`
	MilestoneID string `json:"milestoneId"`
	ContractID  string `json:"contractId"`
	Amount      int64  `json:"amount"`
	// Currency of Amount, copied from the milestone; "" is the contract's main currency.
	Currency  string        `json:"currency"`
	Retention int           `json:"retention"`
	Payable   int64         `json:"payable"`
	Stage     int           `json:"stage"`
	Status    string        `json:"status"`
	History   []PaymentStep `json:"history"`
	// ChainKey is the chain version the payment was raised on ("gov.payment@2").
	// Empty unless approval chains are stored (APPROVAL_CHAINS_FROM_DB).
	ChainKey  string    `json:"chainKey,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// NewPayment builds a payment at its chain's first stage with the payable
// computed and an empty per-stage history.
func NewPayment(id, milestoneID, contractID string, amount int64, retention int) GovPayment {
	m := currentGovMatrix.Load()
	chain := copyChain(m.chains[ChainGovPayment])
	return GovPayment{
		ID: id, MilestoneID: milestoneID, ContractID: contractID,
		Amount: amount, Retention: retention,
		Payable: amount * int64(100-retention) / 100,
		Stage:   0, Status: chain.Desks[0].Desk, History: paymentHistory(chain),
		ChainKey: m.pins[ChainGovPayment],
	}
}

func paymentHistory(chain GovApprovalChain) []PaymentStep {
	hist := make([]PaymentStep, len(chain.Desks))
	for i, d := range chain.Desks {
		hist[i] = PaymentStep{Step: d.Desk}
	}
	return hist
}

func approvalSlots(chain GovApprovalChain) []VariationApproval {
	app := make([]VariationApproval, len(chain.Desks))
	for i, d := range chain.Desks {
		app[i] = VariationApproval{Step: d.Desk}
	}
	return app
}

// GovPaymentPatch corrects a payment's figures. Stage, status and history are
// absent: those are the chain's, exactly as for variations and requisitions.
type GovPaymentPatch struct {
	Amount    *int64 `json:"amount,omitempty"`
	Retention *int   `json:"retention,omitempty"`
}

// RecomputePayable restates the net payable from the amount and retention, so
// the stored figure can never disagree with the two it is derived from.
func (p *GovPayment) RecomputePayable() {
	p.Payable = p.Amount * int64(100-p.Retention) / 100
}

// Advance completes the current pending stage as actor, returning the index
// just completed and whether that completion authorizes disbursement / marks
// paid. The actor must hold the stage (role patterns + its permission); see
// governance_chains.go.
func (p *GovPayment) Advance(a GovActor, date string) (completed int, authorized, paid bool, err error) {
	m := currentGovMatrix.Load()
	key, err := resolveChainKey(m, ChainGovPayment, p.ChainKey)
	if err != nil {
		return -1, false, false, err
	}
	chain := m.chains[key]
	n := len(chain.Desks)
	if p.Stage >= n {
		return -1, false, false, ErrWorkflowComplete
	}
	if len(p.History) < n {
		p.History = paymentHistory(chain)
	}
	desk, completed, _, err := govAdvance(m, key, p.Stage, paymentSteps(p.History), nil, a)
	if err != nil {
		return -1, false, false, err
	}
	p.History[completed] = PaymentStep{Step: desk.Desk, By: a.StoredName(), ByID: a.ID, Date: date}
	p.Stage++
	if p.Stage >= n {
		p.Status = chain.TerminalLabel
		paid = true
	} else {
		p.Status = chain.Desks[p.Stage].Desk
	}
	authorized = desk.Desk == PaymentAuthorizationDesk
	return completed, authorized, paid, nil
}

type VariationApproval struct {
	Step string `json:"step"`
	By   string `json:"by,omitempty"`
	// ByID is the signer's stable identity — see PaymentStep.ByID.
	ByID string `json:"byId,omitempty"`
	Date string `json:"date,omitempty"`
	// Note carries the decline reason on the step that rejected. A refusal with
	// no stated reason leaves the raiser nothing to act on, and the platform
	// requires one at every other approval gate.
	Note string `json:"note,omitempty"`
}

type GovVariation struct {
	ID         string `json:"id"`
	ContractID string `json:"contractId"`
	Number     string `json:"number"`
	Title      string `json:"title"`
	Amount     int64  `json:"amount"`
	// Currency of Amount; "" is the contract's main currency. Another code
	// adds the amount to the contract's value in that currency when approved.
	Currency string `json:"currency"`
	// ExchangeRate is UGX per 1 unit of Currency for this variation; 0 = not set.
	ExchangeRate  float64             `json:"exchangeRate"`
	ExtensionDays int                 `json:"extensionDays"`
	Description   string              `json:"description,omitempty"`
	Reason        string              `json:"reason,omitempty"`
	Impact        string              `json:"impact,omitempty"`
	Status        string              `json:"status"`
	Stage         int                 `json:"stage"`
	Approvals     []VariationApproval `json:"approvals"`
	// ChainKey is the chain version the variation was raised on; see GovPayment.
	ChainKey  string    `json:"chainKey,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// GovVariationPatch corrects a variation's own description. Status, stage and
// approvals are absent on purpose: those belong to /variations/:id/advance and
// /reject, which enforce sequencing and four-eyes. A patch that could set
// `status: "Approved"` would walk around both.
type GovVariationPatch struct {
	Number        *string  `json:"number,omitempty"`
	Title         *string  `json:"title,omitempty"`
	Amount        *int64   `json:"amount,omitempty"`
	Currency      *string  `json:"currency,omitempty"`
	ExchangeRate  *float64 `json:"exchangeRate,omitempty"`
	ExtensionDays *int     `json:"extensionDays,omitempty"`
	Description   *string  `json:"description,omitempty"`
	Reason        *string  `json:"reason,omitempty"`
	Impact        *string  `json:"impact,omitempty"`
}

// NewVariation builds a Pending variation, auto-recording the first stage
// (Project Manager) as approved by the raiser.
func NewVariation(id, contractID, number, title string, amount int64, days int, description, reason, impact string, raisedBy GovActor, date string) GovVariation {
	m := currentGovMatrix.Load()
	chain := copyChain(m.chains[ChainGovVariation])
	app := approvalSlots(chain)
	app[0] = VariationApproval{Step: chain.Desks[0].Desk, By: raisedBy.StoredName(), ByID: raisedBy.ID, Date: date}
	return GovVariation{
		ID: id, ContractID: contractID, Number: number, Title: title, Amount: amount,
		ExtensionDays: days, Description: description, Reason: reason, Impact: impact,
		Status: "Pending", Stage: 1, Approvals: app,
		ChainKey: m.pins[ChainGovVariation],
	}
}

// raiserRecord is who raised a variation/requisition: its first approval.
func raiserRecord(app []VariationApproval) *stepRecord {
	if len(app) == 0 {
		return nil
	}
	return &stepRecord{Step: app[0].Step, By: app[0].By, ByID: app[0].ByID}
}

// advanceApprovals is the shared advance of the two approval-list workflows
// (variations and requisitions).
func advanceApprovals(chainKey, recordedKey string, stage *int, approvals *[]VariationApproval, a GovActor, date string) (approved bool, err error) {
	m := currentGovMatrix.Load()
	chainKey, err = resolveChainKey(m, chainKey, recordedKey)
	if err != nil {
		return false, err
	}
	chain := m.chains[chainKey]
	n := len(chain.Desks)
	if *stage >= n {
		return true, nil
	}
	if len(*approvals) < n {
		*approvals = approvalSlots(chain)
	}
	desk, completed, _, err := govAdvance(m, chainKey, *stage, variationSteps(*approvals), raiserRecord(*approvals), a)
	if err != nil {
		return false, err
	}
	(*approvals)[completed] = VariationApproval{Step: desk.Desk, By: a.StoredName(), ByID: a.ID, Date: date}
	*stage++
	return *stage >= n, nil
}

// rejectApprovals records a refusal on the stage the workflow has reached,
// after checking the actor holds that stage.
func rejectApprovals(chainKey, recordedKey string, stage int, approvals []VariationApproval, a GovActor, date, reason string) error {
	m := currentGovMatrix.Load()
	chainKey, err := resolveChainKey(m, chainKey, recordedKey)
	if err != nil {
		return err
	}
	if err := govAuthorizeReject(m, chainKey, stage, variationSteps(approvals), a, reason); err != nil {
		return err
	}
	at := stage
	if at >= len(approvals) {
		at = len(approvals) - 1
	}
	if at < 0 {
		return nil
	}
	step := approvals[at].Step
	if chain := m.chains[chainKey]; step == "" && at < len(chain.Desks) {
		step = chain.Desks[at].Desk
	}
	approvals[at] = VariationApproval{Step: step, By: a.StoredName(), ByID: a.ID, Date: date, Note: reason}
	return nil
}

// Advance records the next approval as actor. Returns true once fully approved.
func (v *GovVariation) Advance(a GovActor, date string) (approved bool, err error) {
	if v.Status != "Pending" {
		return false, ErrWorkflowComplete
	}
	approved, err = advanceApprovals(ChainGovVariation, v.ChainKey, &v.Stage, &v.Approvals, a, date)
	if err != nil {
		return false, err
	}
	if approved {
		v.Status = "Approved"
	}
	return approved, nil
}

// Reject declines the variation at the stage it has reached, recording who
// declined it and why on that step. The actor must hold that stage, as for an
// advance; a variation that is no longer pending cannot be rejected.
func (v *GovVariation) Reject(a GovActor, date, reason string) error {
	if v.Status != "Pending" {
		return ErrWorkflowComplete
	}
	if err := rejectApprovals(ChainGovVariation, v.ChainKey, v.Stage, v.Approvals, a, date, reason); err != nil {
		return err
	}
	v.Status = "Rejected"
	return nil
}

// ----- inputs -----

type CreatePaymentInput struct {
	Amount    *int64 `json:"amount"`    // optional override; defaults to milestone value
	Retention *int   `json:"retention"` // optional override; defaults to contract retention
}

type CreateVariationInput struct {
	Number        string  `json:"number"`
	Title         string  `json:"title"`
	Amount        int64   `json:"amount"`
	Currency      string  `json:"currency"`
	ExchangeRate  float64 `json:"exchangeRate"`
	ExtensionDays int     `json:"extensionDays"`
	Description   string  `json:"description"`
	Reason        string  `json:"reason"`
	Impact        string  `json:"impact"`
}

type WorkflowActionInput struct {
	// By is accepted for compatibility and ignored: the signer is always the
	// verified session. A body naming someone else is logged, never honoured.
	By string `json:"by"`
	// Reason is required on a reject and ignored on an advance.
	Reason string `json:"reason"`
}

// RetentionAmount is the part of the payment withheld: the amount less the net
// payable. Derived from the stored payable (which truncates), so the three
// figures always add up exactly: retentionAmount + netAmount == amount.
func (p GovPayment) RetentionAmount() int64 { return p.Amount - p.Payable }

// Authorized reports whether the payment has been through the authorization
// desk. Retention counts as held from that point, which is when finance books
// the payable.
func (p GovPayment) Authorized() bool {
	for _, h := range p.History {
		if h.Step == PaymentAuthorizationDesk && h.By != "" {
			return true
		}
	}
	return false
}

// GovRetentionRelease is retention let go to the contractor.
type GovRetentionRelease struct {
	ID         string    `json:"id"`
	ContractID string    `json:"contractId"`
	Amount     int64     `json:"amount"`
	Currency   string    `json:"currency"`
	Reason     string    `json:"reason"`
	ReleasedBy string    `json:"releasedBy"`
	CreatedAt  time.Time `json:"createdAt"`
}

// RetentionHeld is the retention still held on the contract in one currency:
// retention withheld on authorized payments less what has been released.
// Never negative.
func RetentionHeld(c GovContract, payments []GovPayment, releases []GovRetentionRelease, currency string) int64 {
	cur := c.EffectiveCurrency(currency)
	var held int64
	for _, p := range payments {
		if p.ContractID == c.ID && p.Authorized() && c.EffectiveCurrency(p.Currency) == cur {
			held += p.RetentionAmount()
		}
	}
	for _, r := range releases {
		if c.EffectiveCurrency(r.Currency) == cur {
			held -= r.Amount
		}
	}
	if held < 0 {
		return 0
	}
	return held
}

// RetentionReleaseInput is the body of POST /contracts/:id/retention/release.
type RetentionReleaseInput struct {
	Amount   *int64 `json:"amount"`
	Currency string `json:"currency"`
	Reason   string `json:"reason"`
}
