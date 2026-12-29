package models

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Governance is the contract-lifecycle domain that backs the Contract
// Governance System UI (contracts, milestones, deliverables, inspections,
// completion reports). It is modeled separately from the legacy zone-works
// Contract so it can carry the full governance shape and 8-state lifecycle.

// GovStatus is the contract governance lifecycle state.
type GovStatus string

const (
	GovDraft       GovStatus = "Draft"
	GovUnderReview GovStatus = "Under Review"
	GovApproved    GovStatus = "Approved"
	GovActive      GovStatus = "Active"
	GovSuspended   GovStatus = "Suspended"
	GovCompleted   GovStatus = "Completed"
	GovClosed      GovStatus = "Closed"
	GovTerminated  GovStatus = "Terminated"
)

// govTransitions encodes the allowed lifecycle moves. Server-side enforcement
// is a key gap the client-only prototype lacks.
var govTransitions = map[GovStatus][]GovStatus{
	GovDraft:       {GovUnderReview, GovTerminated},
	GovUnderReview: {GovApproved, GovDraft, GovTerminated},
	GovApproved:    {GovActive, GovTerminated},
	GovActive:      {GovSuspended, GovCompleted, GovTerminated},
	GovSuspended:   {GovActive, GovTerminated},
	GovCompleted:   {GovClosed},
	GovClosed:      {},
	GovTerminated:  {},
}

// Valid reports whether s is a known status.
func (s GovStatus) Valid() bool {
	_, ok := govTransitions[s]
	return ok
}

// CanTransitionTo reports whether moving from s to next is allowed. A no-op
// (same status) is always allowed.
func (s GovStatus) CanTransitionTo(next GovStatus) bool {
	if s == next {
		return true
	}
	for _, allowed := range govTransitions[s] {
		if allowed == next {
			return true
		}
	}
	return false
}

// ErrInvalidTransition is returned when a status change violates the lifecycle.
var ErrInvalidTransition = errors.New("invalid contract status transition")

// ExecutionStatus is the operational execution state of a work-order, a
// SEPARATE axis from the GovStatus lifecycle. It mirrors the Status column of
// the Construction Department monthly-report Tracker sheet.
type ExecutionStatus string

const (
	ExecNotStarted ExecutionStatus = "Not Started"
	ExecOngoing    ExecutionStatus = "Ongoing"
	ExecPaused     ExecutionStatus = "Paused"
	ExecHalted     ExecutionStatus = "Halted"
	ExecCompleted  ExecutionStatus = "Completed"
)

var execStatuses = map[ExecutionStatus]bool{
	ExecNotStarted: true, ExecOngoing: true, ExecPaused: true,
	ExecHalted: true, ExecCompleted: true,
}

// Valid reports whether e is a known execution status.
func (e ExecutionStatus) Valid() bool { return execStatuses[e] }

// NormalizeExecutionStatus maps a free-form sheet status string to a canonical
// ExecutionStatus, defaulting to ExecNotStarted when unrecognized.
func NormalizeExecutionStatus(s string) ExecutionStatus {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "completed", "complete", "done", "finished":
		return ExecCompleted
	case "ongoing", "active", "in progress", "in-progress":
		return ExecOngoing
	case "halted", "stopped":
		return ExecHalted
	case "paused", "on hold", "on-hold":
		return ExecPaused
	case "not started", "not-started", "pending", "":
		return ExecNotStarted
	default:
		return ExecNotStarted
	}
}

// MilestoneGovStatus values (free-form but documented for the UI).
const (
	MSPending      = "Pending"
	MSInProgress   = "In Progress"
	MSVerification = "Verification Requested"
	MSInspection   = "Under Inspection"
	MSApproved     = "Approved"
	MSRejected     = "Rejected"
	MSPaid         = "Paid"
	MSCompleted    = "Completed"
)

// ValidMilestoneStatus reports whether s is one of the known milestone states.
func ValidMilestoneStatus(s string) bool {
	switch s {
	case MSPending, MSInProgress, MSVerification, MSInspection,
		MSApproved, MSRejected, MSPaid, MSCompleted:
		return true
	}
	return false
}

// ----- nested value objects -----

type GovDoc struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Size       string `json:"size,omitempty"`
	UploadedBy string `json:"uploadedBy,omitempty"`
	Date       string `json:"date,omitempty"`
	Version    int    `json:"version,omitempty"`
	Cat        string `json:"cat,omitempty"`
	// Key is the object-storage key when the document was uploaded to the S3
	// bucket (empty for legacy/manual entries). Download URLs are presigned
	// on demand from this key.
	Key string `json:"key,omitempty"`
}

type GovActivity struct {
	Date  string `json:"date"`
	Actor string `json:"actor"`
	// ByID is the actor's stable identity (session email, else user id), so a
	// rule about who did something does not rest on a display name. Entries
	// written before it existed have none.
	ByID   string `json:"byId,omitempty"`
	Action string `json:"action"`
}

// CreatedBy reports whether a created this contract: the actor of its first
// activity entry. Older entries carry only a name and are compared on every
// name a goes by, erring towards yes. Imported contracts were created by nobody.
func (c GovContract) CreatedBy(a GovActor) bool {
	if len(c.Activity) == 0 {
		return false
	}
	first := c.Activity[0]
	return a.signed(stepRecord{By: first.Actor, ByID: first.ByID})
}

// Ended reports a contract whose life is over: its terms no longer change.
func (s GovStatus) Ended() bool { return s == GovClosed || s == GovTerminated }

type ScopeItem struct {
	Task   string `json:"task"`
	Desc   string `json:"desc,omitempty"`
	Target string `json:"target,omitempty"`
	Status string `json:"status,omitempty"`
}

type Deliverable struct {
	Name string `json:"name"`
	Done bool   `json:"done"`
}

type ChecklistItem struct {
	Item string `json:"item"`
	Done bool   `json:"done"`
	By   string `json:"by,omitempty"`
	Date string `json:"date,omitempty"`
}

type GovComment struct {
	Author string `json:"author"`
	Role   string `json:"role,omitempty"`
	Text   string `json:"text"`
	Date   string `json:"date,omitempty"`
}

type Inspection struct {
	Date           string `json:"date"`
	Inspector      string `json:"inspector"`
	Observations   string `json:"observations,omitempty"`
	Issues         string `json:"issues,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
}

type CompletionReport struct {
	No   string `json:"no"`
	Date string `json:"date"`
	PM   string `json:"pm,omitempty"`
	Dept string `json:"dept,omitempty"`
}

// ----- aggregates -----

type GovMilestone struct {
	ID         string `json:"id"`
	ContractID string `json:"contractId"`
	Name       string `json:"name"`
	Value      int64  `json:"value"`
	// Currency of Value; "" is the contract's main currency.
	Currency         string            `json:"currency"`
	TargetDate       string            `json:"targetDate,omitempty"`
	Status           string            `json:"status"`
	Scope            []ScopeItem       `json:"scope"`
	Deliverables     []Deliverable     `json:"deliverables"`
	Checklist        []ChecklistItem   `json:"checklist"`
	Docs             []GovDoc          `json:"docs"`
	Comments         []GovComment      `json:"comments"`
	Inspection       *Inspection       `json:"inspection,omitempty"`
	CompletionReport *CompletionReport `json:"completionReport,omitempty"`
	SortOrder        int               `json:"-"`
}

type GovContract struct {
	ID                string `json:"id"`
	Number            string `json:"number"`
	Name              string `json:"name"`
	Contractor        string `json:"contractor,omitempty"`
	ContractorID      string `json:"contractorId,omitempty"`
	ContractorContact string `json:"contractorContact,omitempty"`
	Type              string `json:"type,omitempty"`
	StartDate         string `json:"startDate,omitempty"`
	EndDate           string `json:"endDate,omitempty"`
	Location          string `json:"location,omitempty"`
	// PM is the contract manager's name. ManagerEmployeeNo is their number in
	// HR and ManagerEmail where notices about the contract reach them; both are
	// blank on names typed before the picker existed.
	PM                string `json:"pm,omitempty"`
	ManagerEmployeeNo string `json:"managerEmployeeNo,omitempty"`
	ManagerEmail      string `json:"managerEmail,omitempty"`
	Department        string `json:"department,omitempty"`
	Value             int64  `json:"value"`
	// Currency is the ISO-ish code the value/milestones/payments are in
	// (e.g. UGX, USD, EUR). Empty defaults to UGX.
	Currency string `json:"currency,omitempty"`
	// OtherValues is value in currencies other than Currency, added by
	// approved variations priced in them: {"USD": 40000}. Read-only to
	// clients; only variation approval writes it.
	OtherValues map[string]int64 `json:"otherValues"`
	// ExchangeRate is UGX per 1 unit of Currency (1 for UGX; 0 = not set),
	// the rate agreed on the contract, as finance records rates.
	ExchangeRate      float64         `json:"exchangeRate"`
	Retention         int             `json:"retention"`
	Status            GovStatus       `json:"status"`
	ExecutionStatus   ExecutionStatus `json:"executionStatus,omitempty"`
	Progress          int             `json:"progress"`
	Received          int64           `json:"received"`
	VariationTotal    int64           `json:"variationTotal"`
	PlannedCompletion string          `json:"plannedCompletion,omitempty"`
	// PMProjectID links this contract to a parent Project Management project.
	// A Project owns Contracts; the project-management consumer keys on this to
	// attach the contract to its project.
	PMProjectID string `json:"pmProjectId,omitempty"`
	// ConversationID is the iag-chat discussion thread for this contract,
	// find-or-created on contract creation. Empty when chat is not configured.
	ConversationID string         `json:"conversationId,omitempty"`
	Documents      []GovDoc       `json:"documents"`
	Activity       []GovActivity  `json:"activity"`
	Milestones     []GovMilestone `json:"milestones,omitempty"`
	CreatedAt      time.Time      `json:"createdAt"`
	UpdatedAt      time.Time      `json:"updatedAt"`
}

// ----- inputs -----

type GovContractInput struct {
	Number            string          `json:"number"`
	Name              string          `json:"name"`
	Contractor        string          `json:"contractor"`
	ContractorID      string          `json:"contractorId"`
	ContractorContact string          `json:"contractorContact"`
	Type              string          `json:"type"`
	StartDate         string          `json:"startDate"`
	EndDate           string          `json:"endDate"`
	Location          string          `json:"location"`
	PM                string          `json:"pm"`
	ManagerEmployeeNo string          `json:"managerEmployeeNo"`
	ManagerEmail      string          `json:"managerEmail"`
	Department        string          `json:"department"`
	Value             int64           `json:"value"`
	Currency          string          `json:"currency"`
	ExchangeRate      float64         `json:"exchangeRate"`
	Retention         int             `json:"retention"`
	Status            GovStatus       `json:"status"`
	ExecutionStatus   ExecutionStatus `json:"executionStatus"`
	Progress          int             `json:"progress"`
	Received          int64           `json:"received"`
	VariationTotal    int64           `json:"variationTotal"`
	PlannedCompletion string          `json:"plannedCompletion"`
	PMProjectID       string          `json:"pmProjectId"`
	Documents         []GovDoc        `json:"documents"`
}

type GovContractPatch struct {
	// Number is the human contract code. It is unique, so a change is checked
	// against the register before it is applied; blank is refused rather than
	// read as "clear it".
	Number            *string          `json:"number,omitempty"`
	Name              *string          `json:"name,omitempty"`
	Contractor        *string          `json:"contractor,omitempty"`
	ContractorID      *string          `json:"contractorId,omitempty"`
	ContractorContact *string          `json:"contractorContact,omitempty"`
	Type              *string          `json:"type,omitempty"`
	StartDate         *string          `json:"startDate,omitempty"`
	EndDate           *string          `json:"endDate,omitempty"`
	Location          *string          `json:"location,omitempty"`
	PM                *string          `json:"pm,omitempty"`
	ManagerEmployeeNo *string          `json:"managerEmployeeNo,omitempty"`
	ManagerEmail      *string          `json:"managerEmail,omitempty"`
	Department        *string          `json:"department,omitempty"`
	Value             *int64           `json:"value,omitempty"`
	Currency          *string          `json:"currency,omitempty"`
	ExchangeRate      *float64         `json:"exchangeRate,omitempty"`
	Retention         *int             `json:"retention,omitempty"`
	Status            *GovStatus       `json:"status,omitempty"`
	ExecutionStatus   *ExecutionStatus `json:"executionStatus,omitempty"`
	Progress          *int             `json:"progress,omitempty"`
	Received          *int64           `json:"received,omitempty"`
	VariationTotal    *int64           `json:"variationTotal,omitempty"`
	PlannedCompletion *string          `json:"plannedCompletion,omitempty"`
	PMProjectID       *string          `json:"pmProjectId,omitempty"`
	Documents         *[]GovDoc        `json:"documents,omitempty"`
}

type GovMilestoneInput struct {
	// ContractID is accepted and ignored: the create route carries the
	// contract in its path (`POST /contracts/:id/milestones`), and a client
	// that echoes the row's field back must not be refused for it — the
	// decoder rejects unknown keys, so without this the whole create failed.
	ContractID   string          `json:"contractId"`
	Name         string          `json:"name"`
	Value        int64           `json:"value"`
	Currency     string          `json:"currency"`
	TargetDate   string          `json:"targetDate"`
	Status       string          `json:"status"`
	Scope        []ScopeItem     `json:"scope"`
	Deliverables []Deliverable   `json:"deliverables"`
	Checklist    []ChecklistItem `json:"checklist"`
	Docs         []GovDoc        `json:"docs"`
	Comments     []GovComment    `json:"comments"`
}

type GovMilestonePatch struct {
	// A milestone is created under a contract, but it can be filed under the
	// wrong one. Nothing else could correct that: the create path takes the
	// contract from the URL and the patch used to have no field for it, so the
	// row was stuck where it landed.
	ContractID       *string           `json:"contractId,omitempty"`
	Name             *string           `json:"name,omitempty"`
	Value            *int64            `json:"value,omitempty"`
	Currency         *string           `json:"currency,omitempty"`
	TargetDate       *string           `json:"targetDate,omitempty"`
	Status           *string           `json:"status,omitempty"`
	Scope            *[]ScopeItem      `json:"scope,omitempty"`
	Deliverables     *[]Deliverable    `json:"deliverables,omitempty"`
	Checklist        *[]ChecklistItem  `json:"checklist,omitempty"`
	Docs             *[]GovDoc         `json:"docs,omitempty"`
	Comments         *[]GovComment     `json:"comments,omitempty"`
	Inspection       *Inspection       `json:"inspection,omitempty"`
	CompletionReport *CompletionReport `json:"completionReport,omitempty"`
}

// NewGovID mints a prefixed random id (e.g. GCT-9F3A1B).
func NewGovID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + strings.ToUpper(hex.EncodeToString(b[:]))
}
