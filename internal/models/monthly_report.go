package models

import (
	"sort"
	"time"
)

// Monthly Report (MR) domain: the entities behind the Inspire Africa
// Construction Department monthly report. A Contractor is the normalized parent
// of many GovContract work-orders; a ProgressReport is a per-(contract, period)
// snapshot; a Valuation is a contractor-level IPC verification.

// ----- Contractors -----

type GovContractor struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Contact string `json:"contact,omitempty"`
	// PlatformUserID / UserEmail bind this contractor to a login so that user is
	// scoped to this contractor's contracts in the portal. Either matches.
	//
	// UserEmail is the LOGIN binding and is not the same thing as Email below,
	// which is the contractor's business contact address. They are often the
	// same value; conflating the columns would grant portal access to whoever a
	// contact address was last set to.
	PlatformUserID string `json:"platformUserId,omitempty"`
	UserEmail      string `json:"userEmail,omitempty"`
	// Master-data columns carried by the Contract Manager app (migration 019).
	Company        string `json:"company,omitempty"`
	Code           string `json:"code,omitempty"`
	Username       string `json:"username,omitempty"`
	Type           string `json:"type,omitempty"`
	Address        string `json:"address,omitempty"`
	Phone          string `json:"phone,omitempty"`
	Email          string `json:"email,omitempty"`
	PaymentDetails string `json:"paymentDetails,omitempty"`
	Trade          string `json:"trade,omitempty"`
	Status         string `json:"status,omitempty"`
	Notes          string `json:"notes,omitempty"`
	Attachments    string `json:"attachments,omitempty"`
	// PartyID is the platform supplier (procurement vendor / finance party)
	// this contractor is (migration 027); empty when not linked.
	PartyID   string    `json:"partyId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SupplierParty is one supplier from the platform master, mirrored from
// party.vendor.upserted (procurement and finance publish it).
type SupplierParty struct {
	PartyID   string    `json:"partyId"`
	Code      string    `json:"code,omitempty"`
	Name      string    `json:"name"`
	Email     string    `json:"email,omitempty"`
	Phone     string    `json:"phone,omitempty"`
	Currency  string    `json:"currency,omitempty"`
	Status    string    `json:"status,omitempty"`
	Source    string    `json:"source,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type GovContractorInput struct {
	Name           string `json:"name"`
	Contact        string `json:"contact"`
	PlatformUserID string `json:"platformUserId"`
	UserEmail      string `json:"userEmail"`
	Company        string `json:"company"`
	Code           string `json:"code"`
	Username       string `json:"username"`
	Type           string `json:"type"`
	Address        string `json:"address"`
	Phone          string `json:"phone"`
	Email          string `json:"email"`
	PaymentDetails string `json:"paymentDetails"`
	Trade          string `json:"trade"`
	Status         string `json:"status"`
	Notes          string `json:"notes"`
	Attachments    string `json:"attachments"`
	PartyID        string `json:"partyId"`
}

type GovContractorPatch struct {
	Name           *string `json:"name,omitempty"`
	Contact        *string `json:"contact,omitempty"`
	PlatformUserID *string `json:"platformUserId,omitempty"`
	UserEmail      *string `json:"userEmail,omitempty"`
	Company        *string `json:"company,omitempty"`
	Code           *string `json:"code,omitempty"`
	Username       *string `json:"username,omitempty"`
	Type           *string `json:"type,omitempty"`
	Address        *string `json:"address,omitempty"`
	Phone          *string `json:"phone,omitempty"`
	Email          *string `json:"email,omitempty"`
	PaymentDetails *string `json:"paymentDetails,omitempty"`
	Trade          *string `json:"trade,omitempty"`
	Status         *string `json:"status,omitempty"`
	Notes          *string `json:"notes,omitempty"`
	Attachments    *string `json:"attachments,omitempty"`
	PartyID        *string `json:"partyId,omitempty"`
}

// ApplyTo folds a patch onto an existing contractor. Only fields present in the
// request body are touched, which is what keeps a partial update from blanking
// the columns the caller did not send.
func (p GovContractorPatch) ApplyTo(c *GovContractor) {
	for _, f := range []struct {
		in  *string
		out *string
	}{
		{p.Name, &c.Name},
		{p.Contact, &c.Contact},
		{p.PlatformUserID, &c.PlatformUserID},
		{p.UserEmail, &c.UserEmail},
		{p.Company, &c.Company},
		{p.Code, &c.Code},
		{p.Username, &c.Username},
		{p.Type, &c.Type},
		{p.Address, &c.Address},
		{p.Phone, &c.Phone},
		{p.Email, &c.Email},
		{p.PaymentDetails, &c.PaymentDetails},
		{p.Trade, &c.Trade},
		{p.Status, &c.Status},
		{p.Notes, &c.Notes},
		{p.Attachments, &c.Attachments},
		{p.PartyID, &c.PartyID},
	} {
		if f.in != nil {
			*f.out = *f.in
		}
	}
}

// GovProjectManager is a governed, reusable person who runs contracts — the
// source for the contract form's "Project manager" dropdown (select or add new).
type GovProjectManager struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type GovProjectManagerInput struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// ----- Progress reports (per contract, per period) -----

type ProgressReport struct {
	ID                 string    `json:"id"`
	ContractID         string    `json:"contractId"`
	Period             string    `json:"period"` // e.g. "2026-05"
	Progress           int       `json:"progress"`
	ExecutionStatus    string    `json:"executionStatus,omitempty"`
	CurrentActivity    string    `json:"currentActivity,omitempty"`
	Accomplishments    string    `json:"accomplishments,omitempty"`
	Challenges         string    `json:"challenges,omitempty"`
	Interventions      string    `json:"interventions,omitempty"`
	Responsible        string    `json:"responsible,omitempty"`
	TargetDate         string    `json:"targetDate,omitempty"`
	ProposedStart      string    `json:"proposedStart,omitempty"`
	ProposedCompletion string    `json:"proposedCompletion,omitempty"`
	Duration           string    `json:"duration,omitempty"`
	PlannedNext        string    `json:"plannedNext,omitempty"`
	PlannedProgress    int       `json:"plannedProgress"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

type ProgressReportInput struct {
	Period             string `json:"period"`
	Progress           int    `json:"progress"`
	ExecutionStatus    string `json:"executionStatus"`
	CurrentActivity    string `json:"currentActivity"`
	Accomplishments    string `json:"accomplishments"`
	Challenges         string `json:"challenges"`
	Interventions      string `json:"interventions"`
	Responsible        string `json:"responsible"`
	TargetDate         string `json:"targetDate"`
	ProposedStart      string `json:"proposedStart"`
	ProposedCompletion string `json:"proposedCompletion"`
	Duration           string `json:"duration"`
	PlannedNext        string `json:"plannedNext"`
	PlannedProgress    int    `json:"plannedProgress"`
}

// ----- Valuations (the "Contractors verified" sheet) -----

type Valuation struct {
	ID                       string `json:"id"`
	ContractorID             string `json:"contractorId,omitempty"`
	ContractorName           string `json:"contractorName"`
	Period                   string `json:"period,omitempty"`
	ContractSum              int64  `json:"contractSum"`
	AmountPaid               int64  `json:"amountPaid"`
	VerifiedValueOwed        int64  `json:"verifiedValueOwed"`
	ConsultantRecommendation int64  `json:"consultantRecommendation"`
	CEOApproval              int64  `json:"ceoApproval"`
	Remarks                  string `json:"remarks,omitempty"`
	VerifiedDate             string `json:"verifiedDate,omitempty"`
	// Commercial fields (migration 024). A valuation is the contractor's
	// invoice as well as a row on the monthly report, and the invoice half
	// needs its own reference, dates, currency and tax.
	Reference   string          `json:"reference,omitempty"`
	DueDate     string          `json:"dueDate,omitempty"`
	Currency    string          `json:"currency,omitempty"`
	Division    string          `json:"division,omitempty"`
	Tax         int64           `json:"tax"`
	Status      ValuationStatus `json:"status"`
	Attachments string          `json:"attachments,omitempty"`
	// Computed on read, never stored — see migration 024.
	BalanceDue int64     `json:"balanceDue"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// ValuationStatus is the document state of a contractor invoice. It is separate
// from the payment arithmetic: a valuation can be fully paid and still be Void,
// and "how much is outstanding" is answered by BalanceDue, not by this.
type ValuationStatus string

const (
	ValuationDraft     ValuationStatus = "Draft"
	ValuationSubmitted ValuationStatus = "Submitted"
	ValuationApproved  ValuationStatus = "Approved"
	ValuationPaid      ValuationStatus = "Paid"
	ValuationVoid      ValuationStatus = "Void"
	ValuationCancelled ValuationStatus = "Cancelled"
)

func (s ValuationStatus) Valid() bool {
	switch s {
	case ValuationDraft, ValuationSubmitted, ValuationApproved,
		ValuationPaid, ValuationVoid, ValuationCancelled:
		return true
	}
	return false
}

// Balance recomputes the outstanding amount. Called on every read so the value
// the API returns can never disagree with the two columns it derives from.
func (v *Valuation) Balance() int64 { return v.VerifiedValueOwed - v.AmountPaid }

type ValuationInput struct {
	ContractorID             string          `json:"contractorId"`
	ContractorName           string          `json:"contractorName"`
	Period                   string          `json:"period"`
	ContractSum              int64           `json:"contractSum"`
	AmountPaid               int64           `json:"amountPaid"`
	VerifiedValueOwed        int64           `json:"verifiedValueOwed"`
	ConsultantRecommendation int64           `json:"consultantRecommendation"`
	CEOApproval              int64           `json:"ceoApproval"`
	Remarks                  string          `json:"remarks"`
	VerifiedDate             string          `json:"verifiedDate"`
	Reference                string          `json:"reference"`
	DueDate                  string          `json:"dueDate"`
	Currency                 string          `json:"currency"`
	Division                 string          `json:"division"`
	Tax                      int64           `json:"tax"`
	Status                   ValuationStatus `json:"status"`
	Attachments              string          `json:"attachments"`
}

// ----- Challenges register (report-level, period-scoped) -----

// Challenge is an issue from the monthly report: an issue category, who it
// affects, the recommended action, and the owner. It is period-scoped, and may
// also name the contract it is about (ContractID); "" means report-wide.
type Challenge struct {
	ID          string    `json:"id"`
	ContractID  string    `json:"contractId"`
	Period      string    `json:"period"`
	Seq         int       `json:"seq"`
	Category    string    `json:"category"`
	Description string    `json:"description"`
	Affected    string    `json:"affected,omitempty"`
	Priority    string    `json:"priority"`
	Action      string    `json:"action,omitempty"`
	Owner       string    `json:"owner,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type ChallengeInput struct {
	// ContractID links the challenge to a contract. On update, leaving it out
	// keeps the current link and "" removes it.
	ContractID  *string `json:"contractId"`
	Period      string  `json:"period"`
	Category    string  `json:"category"`
	Description string  `json:"description"`
	Affected    string  `json:"affected"`
	Priority    string  `json:"priority"`
	Action      string  `json:"action"`
	Owner       string  `json:"owner"`
}

// ----- Action-item tracker (report-level, period-scoped) -----

// ActionItem is a follow-up from the monthly report: a prioritized task with a
// responsible party, target date, and status.
type ActionItem struct {
	ID        string    `json:"id"`
	Period    string    `json:"period"`
	Seq       int       `json:"seq"`
	Priority  string    `json:"priority"`
	Text      string    `json:"text"`
	Party     string    `json:"party,omitempty"`
	Target    string    `json:"target,omitempty"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type ActionItemInput struct {
	Period   string `json:"period"`
	Priority string `json:"priority"`
	Text     string `json:"text"`
	Party    string `json:"party"`
	Target   string `json:"target"`
	Status   string `json:"status"`
}

// ----- Executive summary rollup (computed, not stored) -----

type ContractorSummary struct {
	Contractor  string `json:"contractor"`
	Total       int    `json:"total"`
	Completed   int    `json:"completed"`
	Ongoing     int    `json:"ongoing"`
	Halted      int    `json:"halted"`
	Paused      int    `json:"paused"`
	NotStarted  int    `json:"notStarted"`
	AvgProgress int    `json:"avgProgress"`
}

type MonthlySummary struct {
	Period         string              `json:"period"`
	TotalContracts int                 `json:"totalContracts"`
	Completed      int                 `json:"completed"`
	Ongoing        int                 `json:"ongoing"`
	Halted         int                 `json:"halted"`
	Paused         int                 `json:"paused"`
	NotStarted     int                 `json:"notStarted"`
	TotalValue     int64               `json:"totalValue"`
	TotalReceived  int64               `json:"totalReceived"`
	ByContractor   []ContractorSummary `json:"byContractor"`
}

// BuildMonthlySummary computes the Executive Summary rollup for a period. For
// each contract it prefers the period's progress report (execution status +
// progress %) when one exists, otherwise the contract's current operational
// fields. reports must already be filtered to the target period.
func BuildMonthlySummary(period string, contracts []GovContract, reports []ProgressReport) MonthlySummary {
	byContract := make(map[string]ProgressReport, len(reports))
	for _, r := range reports {
		byContract[r.ContractID] = r
	}

	sum := MonthlySummary{Period: period}
	groups := map[string]*ContractorSummary{}
	progressTotals := map[string]int{} // contractor -> summed progress (for averaging)

	for _, c := range contracts {
		status := c.ExecutionStatus
		progress := c.Progress
		if r, ok := byContract[c.ID]; ok {
			if r.ExecutionStatus != "" {
				status = NormalizeExecutionStatus(r.ExecutionStatus)
			}
			progress = r.Progress
		}
		if status == "" {
			status = ExecNotStarted
		}

		sum.TotalContracts++
		sum.TotalValue += c.Value
		sum.TotalReceived += c.Received

		name := c.Contractor
		if name == "" {
			name = "Unassigned"
		}
		g, ok := groups[name]
		if !ok {
			g = &ContractorSummary{Contractor: name}
			groups[name] = g
		}
		g.Total++
		progressTotals[name] += progress

		switch status {
		case ExecCompleted:
			sum.Completed++
			g.Completed++
		case ExecOngoing:
			sum.Ongoing++
			g.Ongoing++
		case ExecHalted:
			sum.Halted++
			g.Halted++
		case ExecPaused:
			sum.Paused++
			g.Paused++
		default:
			sum.NotStarted++
			g.NotStarted++
		}
	}

	sum.ByContractor = make([]ContractorSummary, 0, len(groups))
	for name, g := range groups {
		if g.Total > 0 {
			g.AvgProgress = progressTotals[name] / g.Total
		}
		sum.ByContractor = append(sum.ByContractor, *g)
	}
	sort.Slice(sum.ByContractor, func(i, j int) bool {
		return sum.ByContractor[i].Contractor < sum.ByContractor[j].Contractor
	})
	return sum
}
