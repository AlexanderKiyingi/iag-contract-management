package models

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
)

// Requests: general, payment (IPC), oral-payment and equipment / vehicle
// requests, and the approval chains they walk.
//
// The chains match the ERP monolith's exactly (iag-erp-api internal/
// approvalchain): Requestor -> Accounts Assistant -> CSOO -> CFO -> CEO ->
// Finance -> Paid, with the monolith's status strings. While the monolith is
// live it approves these requests and the platform copies its decisions in
// (clone loader 21); the verbs on this side stay off until REQUESTS_ON_PLATFORM
// is turned on. See governance_requests_flow.go for the transitions.

// Chain keys for requests. The record's category picks one.
const (
	ChainRequestGeneral   = "request.general"
	ChainRequestEquipment = "request.equipment"
)

// RequestChainKeys lists the chains requests walk, in display order.
var RequestChainKeys = []string{ChainRequestGeneral, ChainRequestEquipment}

// IsRequestChainKey reports whether key (pinned or not) is a request chain.
func IsRequestChainKey(key string) bool {
	base := BaseChainKey(strings.TrimSpace(key))
	return base == ChainRequestGeneral || base == ChainRequestEquipment
}

// Desk keys of the request chains. The payment desk is the one the code acts
// on (it confirms payment), so it cannot be removed.
const (
	RequestDeskAccounts = "accounts"
	RequestDeskCSOO     = "csoo"
	RequestDeskCFO      = "cfo"
	RequestDeskCEO      = "ceo"
	RequestDeskFinance  = "finance"
)

// RequestTerminal is the status of a fully approved request. Fixed: finance and
// the screens key on it.
const RequestTerminal = "Paid"

// RequestChainLabel is the monolith's label for the no-Project-Manager chain.
const RequestChainLabel = "Requestor → Accounts Assistant → CSOO → CFO → CEO → Finance → Paid"

// Statuses a request carries outside the desks. The desk statuses (Accounts
// Assistant Approved ...) are the chain's.
const (
	ReqStatusDraft     = "Draft"
	ReqStatusReturned  = "Returned for Amendment"
	ReqStatusSubmitted = "Submitted"
	ReqStatusRejected  = "Rejected"
	ReqStatusCancelled = "Cancelled"
	// Equipment / vehicle hand-over after payment.
	ReqStatusIssued         = "Issued"
	ReqStatusEquipReturned  = "Returned"
	reqStatusLegacyPM       = "PM Approved"
	reqStatusLegacyGM       = "GM Approved"
	requestDefaultCurrency  = "UGX"
	requestCategoryLimitMsg = "General, Payment (IPC), Oral payment or Equipment / vehicle"
)

// Request categories (the monolith's "Request type").
const (
	ReqCatGeneral    = "General"
	ReqCatPaymentIPC = "Payment (IPC)"
	ReqCatOral       = "Oral payment"
	ReqCatEquipment  = "Equipment / vehicle"
)

// RequestCategories are the categories this service takes requests in.
var RequestCategories = []string{ReqCatGeneral, ReqCatPaymentIPC, ReqCatOral, ReqCatEquipment}

func normRequestWords(v string) string {
	return strings.Join(strings.Fields(strings.ToLower(v)), " ")
}

// CanonicalRequestCategory maps a spelling of one of the four categories to its
// canonical form, "" when it is not one of them.
func CanonicalRequestCategory(cat string) string {
	switch normRequestWords(cat) {
	case "general":
		return ReqCatGeneral
	case "payment (ipc)", "payment", "payment ipc", "ipc":
		return ReqCatPaymentIPC
	case "oral payment", "oral":
		return ReqCatOral
	case "equipment / vehicle", "equipment/vehicle", "equipment & vehicle", "equipment":
		return ReqCatEquipment
	}
	return ""
}

// CanonicalOrRaw is the canonical category when v is one of the four, else v.
func CanonicalOrRaw(v string) string {
	if c := CanonicalRequestCategory(v); c != "" {
		return c
	}
	return v
}

// RequestChainForCategory is the chain a record of this category walks, and
// whether this service owns the category at all. A blank or unrecognised
// category follows the standard money chain, as in the monolith. Material
// requisitions, fuel, trips, vehicle maintenance and leave belong to other
// services and are left alone (owned = false).
func RequestChainForCategory(cat string) (chainKey string, owned bool) {
	switch normRequestWords(cat) {
	case "material requisition", "material request", "requisition",
		"fuel", "trip", "vehicle maintenance", "maintenance", "leave":
		return "", false
	}
	if CanonicalRequestCategory(cat) == ReqCatEquipment {
		return ChainRequestEquipment, true
	}
	return ChainRequestGeneral, true
}

// RequestExcludedCategories are the categories other services own, lower-case,
// for the list filter.
var RequestExcludedCategories = []string{
	"material requisition", "material request", "requisition",
	"fuel", "trip", "vehicle maintenance", "maintenance", "leave",
}

// ---- permissions ----

const (
	// PermViewRequests reads requests and their chains.
	PermViewRequests = "contracts.view_requests"
	// PermManageRequests raises, edits, submits and cancels one's own requests
	// and records equipment hand-over.
	PermManageRequests = "contracts.manage_requests"
)

// RequestDeskPermission is the permission that signs a request desk
// (approve, reject, return for amendment, pay): contracts.approve_request_<desk>.
func RequestDeskPermission(desk string) string {
	s := strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(desk), "_"), "_")
	return "contracts.approve_request_" + s
}

var requestDeskKeys = []string{RequestDeskAccounts, RequestDeskCSOO, RequestDeskCFO, RequestDeskCEO, RequestDeskFinance}

func requestPermissionDescriptors() []PermissionDescriptor {
	out := []PermissionDescriptor{
		{Name: PermViewRequests, Description: "View general, payment, oral-payment and equipment / vehicle requests and where they stand"},
		{Name: PermManageRequests, Description: "Raise, edit, submit and cancel requests, and record equipment hand-over"},
	}
	labels := map[string]string{
		RequestDeskAccounts: "Accounts Assistant", RequestDeskCSOO: "CSOO", RequestDeskCFO: "CFO",
		RequestDeskCEO: "CEO", RequestDeskFinance: "Finance (confirm payment)",
	}
	for _, d := range requestDeskKeys {
		out = append(out, PermissionDescriptor{
			Name:        RequestDeskPermission(d),
			Description: "Approve, reject or return for amendment a request at the " + labels[d] + " desk",
		})
	}
	return out
}

// ---- the chains ----

// The monolith's role names for each desk, as Go regular expressions
// (internal/approvalchain/chain.go reRole*). No exact iag-admin group exists yet
// for these desks, so the seed matches role and group names the way the
// monolith does; the desk permission is the real gate. Admins can replace them
// with exact groups from the approval chains screen.
//
// The monolith excludes executive role names from the Accounts and Finance
// desks ("Chief Finance Officer" is the CFO, never Finance). That exclusion
// cannot be written as a regular expression without lookahead, so the Finance
// desk is seeded without the bare word "finance": it matches Finance Manager /
// Officer / Clerk, cashier, paymaster, treasurer, accounts payable and the
// accounts desk, but not "Chief Finance Officer" and not a group that is simply
// called "finance" (which, on this platform, many staff belong to). Anyone
// whose group is not covered is added from the approval chains screen.
var (
	requestRolesAccounts = []string{`accounts?\s*assistant`, `account\s*assistant`, `accounts?\s*asst`, `\baa\b`, `accounts?\s*officer`, `\baccountant\b`}
	requestRolesCSOO     = []string{`\bcsoo\b`, `chief\s*strategy`, `chief\s*operating`, `\bcoo\b`}
	requestRolesCFO      = []string{`\bcfo\b`, `chief\s*financ(e|ial)`}
	requestRolesCEO      = []string{`\bceo\b`, `chief\s*executive`}
	// The monolith's Finance pattern, plus the whole accounts desk ("Confirm
	// payment after CEO: Finance + Accounts").
	requestRolesFinance = []string{
		`^\s*finance\s*(manager|officer|clerk)\s*$`, `\bcashier\b`, `\bpaymaster\b`, `\btreasurer\b`,
		`accounts?\s*payable`,
		`accounts?\s*assistant`, `account\s*assistant`, `accounts?\s*asst`, `\baa\b`, `accounts?\s*officer`, `\baccountant\b`,
	}
)

func requestDesks() []approvalchain.Desk {
	return []approvalchain.Desk{
		{Key: RequestDeskAccounts, Label: "Accounts Assistant", RolePatterns: requestRolesAccounts,
			RequiredPerm: RequestDeskPermission(RequestDeskAccounts),
			ActionLabel:  "Approve (Accounts Assistant)", StatusLabel: "Accounts Assistant Approved"},
		{Key: RequestDeskCSOO, Label: "CSOO", RolePatterns: requestRolesCSOO,
			RequiredPerm: RequestDeskPermission(RequestDeskCSOO),
			ActionLabel:  "Approve (CSOO)", StatusLabel: "CSOO Approved"},
		{Key: RequestDeskCFO, Label: "CFO", RolePatterns: requestRolesCFO,
			RequiredPerm: RequestDeskPermission(RequestDeskCFO),
			ActionLabel:  "Approve (CFO)", StatusLabel: "CFO Approved"},
		{Key: RequestDeskCEO, Label: "CEO", RolePatterns: requestRolesCEO,
			RequiredPerm: RequestDeskPermission(RequestDeskCEO),
			ActionLabel:  "Approve (CEO)", StatusLabel: "CEO Approved"},
		{Key: RequestDeskFinance, Label: "Finance", RolePatterns: requestRolesFinance,
			RequiredPerm: RequestDeskPermission(RequestDeskFinance),
			ActionLabel:  "Make payment", StatusLabel: RequestTerminal},
	}
}

// RequestChainDefaults are the request chains as the monolith runs them today,
// for the chain store to seed as version 1.
//
// Both move money. A general, payment (IPC) or oral-payment request is paid by
// Finance; an equipment / vehicle request follows the same chain and the
// monolith treats it as a money chain too (IsMoneyRequestChain: Finance
// settles it with a payment when it carries an amount above zero) because
// hiring or buying equipment costs money. Changing either therefore waits for
// a second person to confirm.
//
// The Accounts Assistant, CSOO and CFO desks are skippable: a senior approver
// signing while an earlier desk is still waiting skips the desks in between
// (the monolith's "senior skip-ahead"). The CEO and Finance desks are not:
// every request reaches the CEO, and paying stays with Finance.
func RequestChainDefaults() []chainstore.Default {
	out := make([]chainstore.Default, 0, len(RequestChainKeys))
	for _, key := range RequestChainKeys {
		out = append(out, chainstore.Default{
			Chain: approvalchain.Chain{
				Key:           key,
				Label:         RequestChainLabel,
				TerminalLabel: RequestTerminal,
				Desks:         requestDesks(),
				// One approver, one signature per request (the monolith's
				// repeat-approver rule).
				NoRepeatApprover: true,
			},
			MovesMoney:     true,
			RequiredDesks:  []approvalchain.DeskKey{RequestDeskFinance},
			SkippableDesks: []approvalchain.DeskKey{RequestDeskAccounts, RequestDeskCSOO, RequestDeskCFO},
		})
	}
	return out
}

// DefaultRequestEngine is the engine over the built-in request chains. It
// serves reads (the tracker) when the chain store is off; writes are only ever
// served from the chain store.
func DefaultRequestEngine() *approvalchain.Engine {
	chains := make([]approvalchain.Chain, 0, len(RequestChainKeys))
	for _, d := range RequestChainDefaults() {
		chains = append(chains, d.Chain)
	}
	return approvalchain.NewEngine(approvalchain.MustRegistry(chains...))
}

// DefaultRequestSkippable is the seeded skippable desk set.
func DefaultRequestSkippable() map[string]bool {
	return map[string]bool{RequestDeskAccounts: true, RequestDeskCSOO: true, RequestDeskCFO: true}
}

// MonolithRequestStatuses are the statuses the monolith knows for these
// requests (iag-erp-api approvalchain.Statuses without the legacy PM / GM
// entries, which are history only). Parity-tested against the seeded chain.
var MonolithRequestStatuses = []string{
	"Draft",
	"Returned for Amendment",
	"Submitted",
	"Accounts Assistant Approved",
	"CSOO Approved",
	"CFO Approved",
	"CEO Approved",
	"Paid",
	"Rejected",
	"Cancelled",
}

// RequestStatuses is every status a request on chain can carry, in walk order:
// the requestor's, one per desk, then the closing ones.
func RequestStatuses(chain *approvalchain.Chain) []string {
	out := []string{ReqStatusDraft, ReqStatusReturned, ReqStatusSubmitted}
	for i, d := range chain.Desks {
		if i == len(chain.Desks)-1 {
			break
		}
		out = append(out, d.PassedStatus())
	}
	out = append(out, chain.Terminal(), ReqStatusRejected, ReqStatusCancelled)
	return out
}

// ReservedRequestStatuses cannot be used as a desk's status label: the code
// gives them their own meaning.
var ReservedRequestStatuses = []string{
	ReqStatusDraft, ReqStatusReturned, ReqStatusSubmitted, ReqStatusRejected, ReqStatusCancelled,
	ReqStatusIssued, ReqStatusEquipReturned, reqStatusLegacyPM, reqStatusLegacyGM,
}

// ValidateRequestChainDef checks a drafted request chain for what this
// service's request flow depends on: a position in the chain is read from the
// status string, so the desks' status labels must be distinct and not collide
// with the closing statuses; the terminal label is fixed; no desk is
// value-banded, skippable only where it can be honoured, and the payment desk
// stays last.
func ValidateRequestChainDef(d chainstore.Definition) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrGovChainInvalid, fmt.Sprintf(format, a...))
	}
	if t := strings.TrimSpace(d.TerminalLabel); t != "" && t != RequestTerminal {
		return bad("the final status is fixed at %q", RequestTerminal)
	}
	if len(d.Desks) < 2 {
		return bad("a request chain needs at least two desks (an approver and the payment desk)")
	}
	if d.AllowAutoApprove {
		return bad("requests cannot be approved without a desk")
	}
	known := knownPermissionSet()
	seen := map[string]string{}
	reserved := map[string]bool{strings.ToLower(RequestTerminal): true}
	for _, r := range ReservedRequestStatuses {
		reserved[strings.ToLower(r)] = true
	}
	last := len(d.Desks) - 1
	for i, desk := range d.Desks {
		if desk.MinValue != 0 {
			return bad("desk %q: value bands are not supported on request chains", desk.Key)
		}
		if desk.RequiredPerm == "" {
			return bad("desk %q needs the permission that signs it (for example %s)", desk.Key, RequestDeskPermission(desk.Key))
		}
		if !known[desk.RequiredPerm] {
			return bad("desk %q: permission %q is not in this service's permission catalogue", desk.Key, desk.RequiredPerm)
		}
		if desk.Skippable && i == last {
			return bad("desk %q: the last desk cannot be skipped", desk.Key)
		}
		if desk.Skippable && desk.Key == RequestDeskFinance {
			return bad("desk %q: paying stays with Finance and cannot be skipped", desk.Key)
		}
		if desk.Key == RequestDeskFinance && i != last {
			return bad("the %q desk must be the last: it confirms payment", RequestDeskFinance)
		}
		label := strings.TrimSpace(desk.StatusLabel)
		if label == "" {
			label = strings.TrimSpace(desk.Label)
			if label == "" {
				label = desk.Key
			}
			label += " Approved"
		}
		if i == last {
			continue
		}
		lc := strings.ToLower(label)
		if reserved[lc] {
			return bad("desk %q: the status %q is already used by the request flow; choose another", desk.Key, label)
		}
		if other, dup := seen[lc]; dup {
			return bad("desks %q and %q would carry the same status %q", other, desk.Key, label)
		}
		seen[lc] = desk.Key
	}
	if d.Desks[last].Key != RequestDeskFinance {
		return bad("the last desk must be %q: it confirms payment", RequestDeskFinance)
	}
	return nil
}

// ---- where a status sits in a chain ----

// RequestPhase is where a request stands relative to its chain.
type RequestPhase int

const (
	// PhaseUnknown: a status the chain does not know.
	PhaseUnknown RequestPhase = iota
	// PhaseRequestor: Draft or Returned for Amendment; with the requester.
	PhaseRequestor
	// PhaseDesk: waiting on the desk at RequestPos.Desk.
	PhaseDesk
	// PhaseDone: Paid (or, for equipment, Issued / Returned).
	PhaseDone
	PhaseRejected
	PhaseCancelled
)

// RequestPos is a request's position in its chain.
type RequestPos struct {
	Phase RequestPhase
	// Desk is the index of the desk the request waits on (PhaseDesk).
	Desk int
}

var (
	reReqRejected  = regexp.MustCompile(`(?i)^(rejected|declined|void|voided)$`)
	reReqCancelled = regexp.MustCompile(`(?i)^(cancelled|canceled)$`)
	reReqReturned  = regexp.MustCompile(`(?i)^(returned for amendment|amendment required|needs amendment)$`)
	reReqDraft     = regexp.MustCompile(`(?i)^draft$`)
	reReqSubmitted = regexp.MustCompile(`(?i)^(pending|submitted|awaiting approval|unapproved|open|in review)$`)
	reReqDone      = regexp.MustCompile(`(?i)^(paid|complete|completed|settled|fulfilled|issued|returned)$`)
)

// RequestPosition reads a status against a chain. It accepts the monolith's
// legacy spellings (Pending, PM Approved, GM Approved, ...), so rows the loader
// copied in resolve the way the monolith resolves them.
func RequestPosition(chain *approvalchain.Chain, status string) RequestPos {
	s := strings.TrimSpace(status)
	switch {
	case s == "" || reReqDraft.MatchString(s) || reReqReturned.MatchString(s):
		return RequestPos{Phase: PhaseRequestor}
	case reReqRejected.MatchString(s):
		return RequestPos{Phase: PhaseRejected}
	case reReqCancelled.MatchString(s):
		return RequestPos{Phase: PhaseCancelled}
	case strings.EqualFold(s, chain.Terminal()), reReqDone.MatchString(s):
		return RequestPos{Phase: PhaseDone}
	case reReqSubmitted.MatchString(s), strings.EqualFold(s, reqStatusLegacyPM):
		return RequestPos{Phase: PhaseDesk, Desk: 0}
	case strings.EqualFold(s, reqStatusLegacyGM):
		// The old GM step: waits on the desk after Accounts Assistant.
		for i, d := range chain.Desks {
			if d.Key == RequestDeskAccounts && i+1 < len(chain.Desks) {
				return RequestPos{Phase: PhaseDesk, Desk: i + 1}
			}
		}
		return RequestPos{Phase: PhaseDesk, Desk: 0}
	}
	for i, d := range chain.Desks {
		if strings.EqualFold(s, d.PassedStatus()) {
			if i+1 >= len(chain.Desks) {
				return RequestPos{Phase: PhaseDone}
			}
			return RequestPos{Phase: PhaseDesk, Desk: i + 1}
		}
	}
	return RequestPos{Phase: PhaseUnknown}
}

// StatusWaitingOn is the status a request carries while it waits on desk i.
func StatusWaitingOn(chain *approvalchain.Chain, i int) string {
	if i <= 0 {
		return ReqStatusSubmitted
	}
	return chain.Desks[i-1].PassedStatus()
}

// StatusesWaitingOn lists the statuses (including the monolith's legacy
// spellings) of a request waiting on desk i, for the desk filter.
func StatusesWaitingOn(chain *approvalchain.Chain, i int) []string {
	out := []string{StatusWaitingOn(chain, i)}
	if i == 0 {
		out = append(out, "Pending", "Awaiting Approval", reqStatusLegacyPM)
	}
	if i > 0 && chain.Desks[i-1].Key == RequestDeskAccounts {
		out = append(out, reqStatusLegacyGM)
	}
	return out
}

// ---- the tracker ----

// RequestTrackerStep is one stop on a request's tracker.
type RequestTrackerStep struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Done    bool   `json:"done"`
	Current bool   `json:"current"`
}

// RequestTracker is a request's progress along its (pinned) chain.
type RequestTracker struct {
	// ChainKey is the chain version the request walks ("request.general@2"),
	// or the chain's plain key when the request is not pinned.
	ChainKey  string               `json:"chainKey"`
	Label     string               `json:"label"`
	Status    string               `json:"status"`
	WaitingOn string               `json:"waitingOn"`
	Steps     []RequestTrackerStep `json:"steps"`
	Desks     []RequestDeskInfo    `json:"desks"`
}

// RequestDeskInfo describes one desk of a request's chain.
type RequestDeskInfo struct {
	Key          string   `json:"key"`
	Label        string   `json:"label"`
	StatusLabel  string   `json:"statusLabel"`
	ActionLabel  string   `json:"actionLabel"`
	RequiredPerm string   `json:"requiredPerm"`
	Groups       []string `json:"groups,omitempty"`
	RolePatterns []string `json:"rolePatterns,omitempty"`
	Skippable    bool     `json:"skippable"`
}

// BuildRequestTracker draws a request's progress the way the monolith's
// tracker does: Requestor, one step per desk, Paid. A rejected or cancelled
// request has no current step.
func BuildRequestTracker(chainKey string, chain *approvalchain.Chain, skippable map[string]bool, status string) RequestTracker {
	pos := RequestPosition(chain, status)
	t := RequestTracker{ChainKey: chainKey, Label: chain.Label, Status: strings.TrimSpace(status)}
	cur := -1
	switch pos.Phase {
	case PhaseRequestor:
		cur = 0
	case PhaseDesk:
		cur = pos.Desk + 1
	case PhaseDone:
		cur = len(chain.Desks) + 2
	}
	steps := []RequestTrackerStep{{ID: "requestor", Label: "Requestor"}}
	for _, d := range chain.Desks {
		steps = append(steps, RequestTrackerStep{ID: string(d.Key), Label: d.Label})
	}
	steps = append(steps, RequestTrackerStep{ID: "paid", Label: chain.Terminal()})
	for i := range steps {
		steps[i].Done = cur > i
		steps[i].Current = cur == i && pos.Phase != PhaseDone
	}
	t.Steps = steps
	t.WaitingOn = RequestWaitingOn(chain, status)
	for _, d := range chain.Desks {
		t.Desks = append(t.Desks, RequestDeskInfo{
			Key: string(d.Key), Label: d.Label, StatusLabel: d.PassedStatus(), ActionLabel: d.Action(),
			RequiredPerm: d.RequiredPerm, Groups: append([]string(nil), d.Groups...),
			RolePatterns: append([]string(nil), d.RolePatterns...), Skippable: skippable[string(d.Key)],
		})
	}
	return t
}

// RequestWaitingOn names who the request waits on, in the monolith's words.
func RequestWaitingOn(chain *approvalchain.Chain, status string) string {
	pos := RequestPosition(chain, status)
	switch pos.Phase {
	case PhaseRequestor:
		if reReqReturned.MatchString(strings.TrimSpace(status)) {
			return "Requestor (amend & resubmit)"
		}
		return "Requestor (submit)"
	case PhaseDesk:
		d := chain.Desks[pos.Desk]
		if string(d.Key) == RequestDeskFinance {
			return d.Label + " (make payment)"
		}
		return d.Label
	case PhaseDone:
		return chain.Terminal()
	case PhaseRejected:
		return "Rejected"
	case PhaseCancelled:
		return "Cancelled"
	}
	return "—"
}

// ---- the record ----

// GovRequest is a general, payment (IPC), oral-payment or equipment / vehicle
// request. It is referred to by its reference (GREQ-0022), never by id.
type GovRequest struct {
	// ID is the row key. It never leaves the service: screens use Reference.
	ID          string   `json:"-"`
	Reference   string   `json:"reference"`
	Subject     string   `json:"subject"`
	Category    string   `json:"category"`
	Department  string   `json:"department"`
	Description string   `json:"description"`
	Priority    string   `json:"priority"`
	Status      string   `json:"status"`
	Amount      *float64 `json:"amount"`
	Currency    string   `json:"currency"`
	RequestedBy string   `json:"requestedBy"`
	Approver    string   `json:"approver"`
	NeededBy    string   `json:"neededBy,omitempty"`
	RequestDate string   `json:"requestDate,omitempty"`
	Project     string   `json:"project,omitempty"`
	Phase       string   `json:"phase,omitempty"`
	Payee       string   `json:"payee,omitempty"`
	RequestType string   `json:"requestType,omitempty"`
	ReturnOn    string   `json:"returnOn,omitempty"`
	Notes       string   `json:"notes"`

	CreatedBy   string `json:"createdBy"`
	CreatedByID string `json:"-"`

	SubmittedAt *time.Time `json:"submittedAt,omitempty"`

	// Sign-offs, one pair per desk the monolith and the platform stamp.
	ApprovedByPM         *string    `json:"approvedByPm,omitempty"`
	ApprovedByPMAt       *time.Time `json:"approvedByPmAt,omitempty"`
	ApprovedByGM         *string    `json:"approvedByGm,omitempty"`
	ApprovedByGMAt       *time.Time `json:"approvedByGmAt,omitempty"`
	ApprovedByAccounts   *string    `json:"approvedByAccounts,omitempty"`
	ApprovedByAccountsAt *time.Time `json:"approvedByAccountsAt,omitempty"`
	ApprovedByCSOO       *string    `json:"approvedByCsoo,omitempty"`
	ApprovedByCSOOAt     *time.Time `json:"approvedByCsooAt,omitempty"`
	ApprovedByCFO        *string    `json:"approvedByCfo,omitempty"`
	ApprovedByCFOAt      *time.Time `json:"approvedByCfoAt,omitempty"`
	ApprovedByCEO        *string    `json:"approvedByCeo,omitempty"`
	ApprovedByCEOAt      *time.Time `json:"approvedByCeoAt,omitempty"`

	PaidBy                *string    `json:"paidBy,omitempty"`
	PaidAt                *time.Time `json:"paidAt,omitempty"`
	PaymentReference      string     `json:"paymentReference,omitempty"`
	SettledWithoutPayment bool       `json:"settledWithoutPayment"`

	RejectedBy      *string    `json:"rejectedBy,omitempty"`
	RejectedAt      *time.Time `json:"rejectedAt,omitempty"`
	RejectionReason *string    `json:"rejectionReason,omitempty"`

	AmendedBy       *string    `json:"amendedBy,omitempty"`
	AmendedAt       *time.Time `json:"amendedAt,omitempty"`
	AmendmentReason string     `json:"amendmentReason,omitempty"`
	AmendedReturnTo string     `json:"amendedReturnTo,omitempty"`
	OriginalAmount  *float64   `json:"originalAmount,omitempty"`

	SkippedSteps  string     `json:"skippedSteps,omitempty"`
	SkippedBy     *string    `json:"skippedBy,omitempty"`
	SkippedByStep *string    `json:"skippedByStep,omitempty"`
	SkippedAt     *time.Time `json:"skippedAt,omitempty"`
	SkippedReason string     `json:"skippedReason,omitempty"`

	AdminOverrideBy     *string    `json:"adminOverrideBy,omitempty"`
	AdminOverrideStep   *string    `json:"adminOverrideStep,omitempty"`
	AdminOverrideAction *string    `json:"adminOverrideAction,omitempty"`
	AdminOverrideAt     *time.Time `json:"adminOverrideAt,omitempty"`

	IssuedOn   string  `json:"issuedOn,omitempty"`
	IssuedBy   *string `json:"issuedBy,omitempty"`
	ReturnedOn string  `json:"returnedOn,omitempty"`

	// ChainKey is the chain version the request walks ("request.general@2").
	ChainKey  string    `json:"chainKey,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// PlatformEditedAt is set by every write made on the platform; the monolith
	// loader leaves such a row alone.
	PlatformEditedAt *time.Time `json:"-"`
}

// AmountValue is the amount as a number, zero when blank.
func (r GovRequest) AmountValue() float64 {
	if r.Amount == nil {
		return 0
	}
	return *r.Amount
}

// HasMoney reports a request that carries an amount above zero: only those need
// a payment when Finance settles them.
func (r GovRequest) HasMoney() bool { return r.AmountValue() > 0 }

// ChainBase is the base chain key of this request's category.
func (r GovRequest) ChainBase() string {
	key, _ := RequestChainForCategory(r.Category)
	return key
}

// RequestSignoff is one standing approval on a request.
type RequestSignoff struct {
	Desk  string     `json:"desk"`
	Label string     `json:"label"`
	By    string     `json:"by"`
	At    *time.Time `json:"at,omitempty"`
}

// RequestStep is one step taken on a request, as stored in gov_request_steps.
type RequestStep struct {
	ID         int64     `json:"-"`
	Action     string    `json:"action"`
	Desk       string    `json:"desk,omitempty"`
	DeskLabel  string    `json:"deskLabel,omitempty"`
	By         string    `json:"by"`
	ByID       string    `json:"-"`
	ByRole     string    `json:"byRole,omitempty"`
	Comment    string    `json:"comment,omitempty"`
	Override   bool      `json:"override,omitempty"`
	Skipped    string    `json:"skipped,omitempty"`
	FromStatus string    `json:"fromStatus"`
	ToStatus   string    `json:"toStatus"`
	Standing   bool      `json:"standing"`
	At         time.Time `json:"at"`
	// Undoes lists the desks whose standing approval this step took back.
	Undoes []string `json:"-"`
}

// Step actions.
const (
	ReqActCreate  = "create"
	ReqActSubmit  = "submit"
	ReqActApprove = "approve"
	ReqActPay     = "pay"
	ReqActReject  = "reject"
	ReqActAmend   = "amend"
	ReqActCancel  = "cancel"
	ReqActIssue   = "issue"
	ReqActReturn  = "return"
	ReqActEdit    = "edit"
)

// Signoffs lists the approvals standing on the request, in chain order. A
// platform approval comes from the step log; a copied-in one (no log) from the
// sign-off columns.
func (r GovRequest) Signoffs(chain *approvalchain.Chain, steps []RequestStep) []RequestSignoff {
	byDesk := map[string]RequestSignoff{}
	for _, s := range steps {
		if (s.Action == ReqActApprove || s.Action == ReqActPay) && s.Standing {
			at := s.At
			byDesk[s.Desk] = RequestSignoff{Desk: s.Desk, By: s.By, At: &at}
		}
	}
	col := map[string]struct {
		by *string
		at *time.Time
	}{
		"pm":                {r.ApprovedByPM, r.ApprovedByPMAt},
		"gm":                {r.ApprovedByGM, r.ApprovedByGMAt},
		RequestDeskAccounts: {r.ApprovedByAccounts, r.ApprovedByAccountsAt},
		RequestDeskCSOO:     {r.ApprovedByCSOO, r.ApprovedByCSOOAt},
		RequestDeskCFO:      {r.ApprovedByCFO, r.ApprovedByCFOAt},
		RequestDeskCEO:      {r.ApprovedByCEO, r.ApprovedByCEOAt},
		RequestDeskFinance:  {r.PaidBy, r.PaidAt},
	}
	var out []RequestSignoff
	add := func(key, label string) {
		if s, ok := byDesk[key]; ok {
			s.Label = label
			out = append(out, s)
			return
		}
		if c, ok := col[key]; ok && c.by != nil && strings.TrimSpace(*c.by) != "" {
			out = append(out, RequestSignoff{Desk: key, Label: label, By: *c.by, At: c.at})
		}
	}
	add("pm", "Project Manager (legacy)")
	add("gm", "General Manager (legacy)")
	for _, d := range chain.Desks {
		add(string(d.Key), d.Label)
	}
	return out
}

// stampColumn writes a desk's sign-off into its column pair, for the desks that
// have one. A desk added later to a chain has none; the step log records it.
func (r *GovRequest) stampColumn(desk, by string, at time.Time) {
	t := at
	switch desk {
	case RequestDeskAccounts:
		r.ApprovedByAccounts, r.ApprovedByAccountsAt = &by, &t
	case RequestDeskCSOO:
		r.ApprovedByCSOO, r.ApprovedByCSOOAt = &by, &t
	case RequestDeskCFO:
		r.ApprovedByCFO, r.ApprovedByCFOAt = &by, &t
	case RequestDeskCEO:
		r.ApprovedByCEO, r.ApprovedByCEOAt = &by, &t
	case RequestDeskFinance:
		r.PaidBy, r.PaidAt = &by, &t
	}
}

// clearColumn removes one desk's sign-off.
func (r *GovRequest) clearColumn(desk string) {
	switch desk {
	case RequestDeskAccounts:
		r.ApprovedByAccounts, r.ApprovedByAccountsAt = nil, nil
	case RequestDeskCSOO:
		r.ApprovedByCSOO, r.ApprovedByCSOOAt = nil, nil
	case RequestDeskCFO:
		r.ApprovedByCFO, r.ApprovedByCFOAt = nil, nil
	case RequestDeskCEO:
		r.ApprovedByCEO, r.ApprovedByCEOAt = nil, nil
	case RequestDeskFinance:
		r.PaidBy, r.PaidAt = nil, nil
	}
}

// clearAllApprovals returns the request to the requestor with no sign-offs, as
// the monolith's clearChainApprovalAudit does. Rejection fields are kept by the
// caller when reopening a rejected request.
func (r *GovRequest) clearAllApprovals() {
	r.ApprovedByPM, r.ApprovedByPMAt = nil, nil
	r.ApprovedByGM, r.ApprovedByGMAt = nil, nil
	for _, d := range requestDeskKeys {
		r.clearColumn(d)
	}
	r.PaymentReference = ""
	r.SettledWithoutPayment = false
	r.RejectedBy, r.RejectedAt, r.RejectionReason = nil, nil, nil
	r.SubmittedAt = nil
	r.SkippedSteps, r.SkippedBy, r.SkippedByStep, r.SkippedAt, r.SkippedReason = "", nil, nil, nil, ""
}
