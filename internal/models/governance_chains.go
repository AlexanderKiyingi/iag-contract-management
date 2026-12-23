package models

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
)

// Governance workflows run on the shared platform approval engine. The desk
// matrix — which stages a chain has, who may hold each, and the permission each
// requires — is database data (contracts.gov_approval_chains /
// gov_approval_desks, migration 026), loaded at boot and on
// POST /v1/governance/approval-chains/reload.
//
// Stage labels double as desk keys, and the desk key is what each stored
// approval's `step` string carries. That keeps the wire format the Contracts UI
// consumes exactly as it was before the matrix moved into the database.
//
// Every desk requires its own permission (contracts.approve_<chain>_<stage>):
// holding governance.update-style module rights is no longer enough to sign a
// stage. Role patterns default to `.+` (any group); the permission is the real
// role check, and admins can tighten patterns per stage.

// Chain keys routed by this service.
const (
	ChainGovPayment     = "gov.payment"
	ChainGovVariation   = "gov.variation"
	ChainGovRequisition = "gov.requisition"
)

// GovernanceChainKeys lists every chain the service routes, in display order.
var GovernanceChainKeys = []string{ChainGovPayment, ChainGovVariation, ChainGovRequisition}

// PaymentAuthorizationDesk is the payment desk whose completion authorizes
// disbursement — the point finance books the payable. It is found by key
// rather than by position so the payment chain can gain or lose other desks.
const PaymentAuthorizationDesk = "Payment Authorization"

// Seed stage lists. These are the stages the chains have always had; migration
// 026 seeds the database with exactly these, and the built-in matrix used until
// (or when) the database cannot be read is built from them too.
var (
	seedPaymentStages     = []string{"PM Approval", "Finance Review", "Payment Authorization", "Paid"}
	seedVariationStages   = []string{"Project Manager", "Department Head", "Procurement", "Management"}
	seedRequisitionStages = []string{"Project Manager", "Department Head", "Finance", "Management"}
)

// chainTerminals are fixed: other services, the UI's filters and this
// service's own status checks key on them.
var chainTerminals = map[string]string{
	ChainGovPayment:     "Paid",
	ChainGovVariation:   "Approved",
	ChainGovRequisition: "Approved",
}

// minDesks: a variation or requisition records its raiser on the first desk at
// creation, so it needs at least one more desk for anyone to approve it.
var minDesks = map[string]int{
	ChainGovPayment:     1,
	ChainGovVariation:   2,
	ChainGovRequisition: 2,
}

// AnyRolePattern matches any group: the seed's role pattern.
const AnyRolePattern = `.+`

// GovApprovalDesk is one stage of a governance chain, as stored and as served
// by the admin API.
type GovApprovalDesk struct {
	// Desk is the desk key and the `step` string stored on approvals.
	Desk  string `json:"desk"`
	Label string `json:"label"`
	// RolePatterns are case-insensitive regexes matched against the caller's
	// platform groups (and coarse role).
	RolePatterns []string `json:"rolePatterns"`
	// RequiredPerm is the permission a caller needs to advance or reject at
	// this stage. Mandatory.
	RequiredPerm string `json:"requiredPerm"`
	// MinValue is reserved for value-banded desks; must be 0 for now.
	MinValue int64 `json:"minValue"`
	// AllowRequester lets the raiser of a variation/requisition sign this stage.
	AllowRequester bool `json:"allowRequester"`
	// Groups are exact group names that hold the desk. Only chains stored with
	// APPROVAL_CHAINS_FROM_DB on carry them; a desk with groups and no role
	// patterns is held by those groups alone.
	Groups []string `json:"groups,omitempty"`
}

// GovApprovalChain is one governance chain: its desks in order plus the
// chain-level flags.
type GovApprovalChain struct {
	ChainKey             string            `json:"chainKey"`
	Label                string            `json:"label"`
	TerminalLabel        string            `json:"terminalLabel"`
	NoSuccessiveApprover bool              `json:"noSuccessiveApprover"`
	Desks                []GovApprovalDesk `json:"desks"`
}

// DeskKeys returns the chain's desk keys in order.
func (c GovApprovalChain) DeskKeys() []string {
	out := make([]string, len(c.Desks))
	for i, d := range c.Desks {
		out[i] = d.Desk
	}
	return out
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// StagePermission is the permission seeded for a (chain, stage):
// contracts.approve_<chain>_<stage in snake_case>, e.g.
// contracts.approve_payment_finance_review.
func StagePermission(chainKey, stage string) string {
	chain := strings.TrimPrefix(chainKey, "gov.")
	s := strings.Trim(nonAlnum.ReplaceAllString(strings.ToLower(stage), "_"), "_")
	return "contracts.approve_" + chain + "_" + s
}

func seedStages(chainKey string) []string {
	switch chainKey {
	case ChainGovPayment:
		return seedPaymentStages
	case ChainGovVariation:
		return seedVariationStages
	case ChainGovRequisition:
		return seedRequisitionStages
	}
	return nil
}

// DefaultGovernanceChains is the built-in matrix: identical to migration 026's
// seed. It is what the service enforces until the database matrix loads, and
// it is strict — every stage requires its permission — so a failed load never
// degrades to "anyone may approve".
func DefaultGovernanceChains() []GovApprovalChain {
	out := make([]GovApprovalChain, 0, len(GovernanceChainKeys))
	for _, key := range GovernanceChainKeys {
		stages := seedStages(key)
		desks := make([]GovApprovalDesk, 0, len(stages))
		for _, s := range stages {
			desks = append(desks, GovApprovalDesk{
				Desk:           s,
				Label:          s,
				RolePatterns:   []string{AnyRolePattern},
				RequiredPerm:   StagePermission(key, s),
				AllowRequester: true,
			})
		}
		out = append(out, GovApprovalChain{
			ChainKey:             key,
			Label:                strings.Join(stages, " → "),
			TerminalLabel:        chainTerminals[key],
			NoSuccessiveApprover: true,
			Desks:                desks,
		})
	}
	return out
}

// StagePermissionDescriptors are the per-stage permissions of the built-in
// matrix, registered with auth at boot.
func StagePermissionDescriptors() []PermissionDescriptor {
	var out []PermissionDescriptor
	for _, c := range DefaultGovernanceChains() {
		noun := strings.TrimPrefix(c.ChainKey, "gov.")
		for _, d := range c.Desks {
			out = append(out, PermissionDescriptor{
				Name:        d.RequiredPerm,
				Description: "Approve the " + d.Label + " stage of a governance " + noun,
			})
		}
	}
	return out
}

// ErrGovChainInvalid wraps every validation failure of a chain definition.
var ErrGovChainInvalid = errors.New("invalid approval chain")

// NormalizeGovChain fills defaults (labels, role patterns, terminal label) and
// trims keys. It does not validate.
func NormalizeGovChain(c GovApprovalChain) GovApprovalChain {
	c.ChainKey = strings.TrimSpace(c.ChainKey)
	if strings.TrimSpace(c.TerminalLabel) == "" {
		c.TerminalLabel = chainTerminals[c.ChainKey]
	}
	desks := make([]GovApprovalDesk, len(c.Desks))
	for i, d := range c.Desks {
		d.Desk = strings.TrimSpace(d.Desk)
		d.Label = strings.TrimSpace(d.Label)
		if d.Label == "" {
			d.Label = d.Desk
		}
		d.RequiredPerm = strings.TrimSpace(d.RequiredPerm)
		var pats []string
		for _, p := range d.RolePatterns {
			if p = strings.TrimSpace(p); p != "" {
				pats = append(pats, p)
			}
		}
		if len(pats) == 0 && len(d.Groups) == 0 {
			pats = []string{AnyRolePattern}
		}
		d.RolePatterns = pats
		desks[i] = d
	}
	c.Desks = desks
	if strings.TrimSpace(c.Label) == "" {
		labels := make([]string, len(desks))
		for i, d := range desks {
			labels[i] = d.Label
		}
		c.Label = strings.Join(labels, " → ")
	}
	return c
}

// ValidateGovChain checks one chain definition, including compiling it into an
// engine registry, so a matrix that cannot route is refused before it is
// written rather than discovered by the next approver.
func ValidateGovChain(c GovApprovalChain) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrGovChainInvalid, fmt.Sprintf(format, a...))
	}
	terminal, known := chainTerminals[c.ChainKey]
	if !known {
		return bad("unknown chain %q (routed chains: %s)", c.ChainKey, strings.Join(GovernanceChainKeys, ", "))
	}
	if c.TerminalLabel != terminal {
		return bad("chain %q: terminal label is fixed at %q", c.ChainKey, terminal)
	}
	if len(c.Desks) < minDesks[c.ChainKey] {
		return bad("chain %q needs at least %d desk(s)", c.ChainKey, minDesks[c.ChainKey])
	}
	known2 := knownPermissionSet()
	hasAuth := false
	for i, d := range c.Desks {
		if d.Desk == "" {
			return bad("desk %d has no key", i+1)
		}
		if d.RequiredPerm == "" {
			return bad("desk %q has no requiredPerm: every stage must name the permission that signs it", d.Desk)
		}
		if !known2[d.RequiredPerm] {
			return bad("desk %q: requiredPerm %q is not in this service's permission catalogue", d.Desk, d.RequiredPerm)
		}
		if d.MinValue != 0 {
			return bad("desk %q: value-banded desks (minValue) are not supported on governance chains yet; use 0", d.Desk)
		}
		if d.Desk == PaymentAuthorizationDesk {
			hasAuth = true
		}
	}
	if c.ChainKey == ChainGovPayment && !hasAuth {
		return bad("chain %q must keep a %q desk: its completion is what instructs finance to book the payable",
			c.ChainKey, PaymentAuthorizationDesk)
	}
	if _, err := approvalchain.NewRegistry(toEngineChain(c)); err != nil {
		return bad("%s", err.Error())
	}
	return nil
}

func toEngineChain(c GovApprovalChain) approvalchain.Chain {
	desks := make([]approvalchain.Desk, 0, len(c.Desks))
	for _, d := range c.Desks {
		desks = append(desks, approvalchain.Desk{
			Key:            approvalchain.DeskKey(d.Desk),
			Label:          d.Label,
			RolePatterns:   append([]string(nil), d.RolePatterns...),
			MinAmount:      float64(d.MinValue),
			RequiredPerm:   d.RequiredPerm,
			AllowRequester: d.AllowRequester,
			Groups:         append([]string(nil), d.Groups...),
		})
	}
	return approvalchain.Chain{
		Key:                  c.ChainKey,
		Label:                c.Label,
		TerminalLabel:        c.TerminalLabel,
		NoSuccessiveApprover: c.NoSuccessiveApprover,
		Desks:                desks,
	}
}

// govMatrix is one immutable snapshot of the matrix: the definitions and the
// engine compiled from them. Swapped atomically so an in-progress advance never
// sees half of an edit.
type govMatrix struct {
	chains map[string]GovApprovalChain
	engine *approvalchain.Engine
	// pins maps a chain key to the pinned key ("gov.payment@3") a new record
	// should store. Empty unless the chains come from the chain store.
	pins map[string]string
}

var currentGovMatrix atomic.Pointer[govMatrix]

func init() {
	m, err := buildGovMatrix(DefaultGovernanceChains())
	if err != nil {
		panic("governance: built-in approval matrix is invalid: " + err.Error())
	}
	currentGovMatrix.Store(m)
}

func buildGovMatrix(defs []GovApprovalChain) (*govMatrix, error) {
	byKey := make(map[string]GovApprovalChain, len(defs))
	engineChains := make([]approvalchain.Chain, 0, len(defs))
	for _, raw := range defs {
		c := NormalizeGovChain(raw)
		if _, dup := byKey[c.ChainKey]; dup {
			return nil, fmt.Errorf("%w: chain %q declared twice", ErrGovChainInvalid, c.ChainKey)
		}
		if err := ValidateGovChain(c); err != nil {
			return nil, err
		}
		byKey[c.ChainKey] = c
		engineChains = append(engineChains, toEngineChain(c))
	}
	for _, key := range GovernanceChainKeys {
		if _, ok := byKey[key]; !ok {
			return nil, fmt.Errorf("%w: chain %q is missing", ErrGovChainInvalid, key)
		}
	}
	reg, err := approvalchain.NewRegistry(engineChains...)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrGovChainInvalid, err.Error())
	}
	return &govMatrix{chains: byKey, engine: approvalchain.NewEngine(reg)}, nil
}

// InstallGovernanceChains validates a complete matrix (all routed chains) and
// swaps it in. On error the running matrix is left untouched.
func InstallGovernanceChains(defs []GovApprovalChain) error {
	m, err := buildGovMatrix(defs)
	if err != nil {
		return err
	}
	currentGovMatrix.Store(m)
	return nil
}

// ValidateGovMatrix checks a complete matrix without installing it.
func ValidateGovMatrix(defs []GovApprovalChain) error {
	_, err := buildGovMatrix(defs)
	return err
}

// ResetGovernanceChains reinstates the built-in matrix. For tests.
func ResetGovernanceChains() {
	m, _ := buildGovMatrix(DefaultGovernanceChains())
	currentGovMatrix.Store(m)
}

// GovernanceChains returns the live matrix in display order.
func GovernanceChains() []GovApprovalChain {
	m := currentGovMatrix.Load()
	out := make([]GovApprovalChain, 0, len(GovernanceChainKeys))
	for _, key := range GovernanceChainKeys {
		out = append(out, copyChain(m.chains[key]))
	}
	return out
}

// GovernanceChain returns one live chain.
func GovernanceChain(key string) (GovApprovalChain, bool) {
	c, ok := currentGovMatrix.Load().chains[key]
	return copyChain(c), ok
}

func copyChain(c GovApprovalChain) GovApprovalChain {
	desks := make([]GovApprovalDesk, len(c.Desks))
	for i, d := range c.Desks {
		d.RolePatterns = append([]string(nil), d.RolePatterns...)
		d.Groups = append([]string(nil), d.Groups...)
		desks[i] = d
	}
	c.Desks = desks
	return c
}

// ---------------- actors ----------------

// GovActor is the person signing a governance stage. It is built from the
// verified session only — never from a request body — so the identity the
// segregation-of-duties rules compare is the one auth vouched for.
type GovActor struct {
	// ID is the stable identity: the session email, else the platform user id.
	ID          string
	Email       string
	UserID      string
	DisplayName string
	// Roles are the caller's platform groups plus their coarse role; matched
	// against each desk's role patterns.
	Roles []string
	// Admin (admin/super_admin) bypasses role patterns and stage permissions —
	// never segregation of duties.
	Admin   bool
	HasPerm func(code string) bool
}

// GovActorFromSession builds the approver from the verified session.
func GovActorFromSession(sess Session) GovActor {
	a := GovActor{
		Email:       strings.TrimSpace(sess.Email),
		UserID:      strings.TrimSpace(sess.UserID),
		DisplayName: strings.TrimSpace(sess.DisplayName),
		Admin:       sess.Role == "super_admin" || sess.Role == "admin",
	}
	a.ID = a.Email
	if a.ID == "" {
		a.ID = a.UserID
	}
	seen := map[string]bool{}
	for _, r := range append(append([]string(nil), sess.Groups...), sess.Role) {
		r = strings.TrimSpace(r)
		if r == "" || seen[strings.ToLower(r)] {
			continue
		}
		seen[strings.ToLower(r)] = true
		a.Roles = append(a.Roles, r)
	}
	a.HasPerm = func(code string) bool { return sessionHasPermission(sess, code) }
	return a
}

// StoredName is what an approval's `by` records: the display name the UI shows,
// falling back to the identity.
func (a GovActor) StoredName() string {
	if a.DisplayName != "" {
		return a.DisplayName
	}
	return a.ID
}

// Anonymous reports a session with no usable identity.
func (a GovActor) Anonymous() bool { return a.ID == "" }

// Matches reports whether s names this actor — by identity, user id, or
// display name.
func (a GovActor) Matches(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for _, id := range []string{a.ID, a.Email, a.UserID, a.DisplayName} {
		if id != "" && strings.EqualFold(id, s) {
			return true
		}
	}
	return false
}

// signed reports whether a stored step was signed by this actor.
//
// Steps written since migration 026 carry byId, the signer's stable identity,
// and are compared on it alone. Older steps carry only the display name (or
// whatever a body override put there), so they are compared against every name
// this actor goes by — erring towards blocking rather than letting the person
// who signed a legacy stage sign the next one under a different spelling.
func (a GovActor) signed(r stepRecord) bool {
	if isSystemSigner(r) {
		return false
	}
	if id := strings.TrimSpace(r.ByID); id != "" {
		return strings.EqualFold(id, a.ID) || strings.EqualFold(id, a.Email) || strings.EqualFold(id, a.UserID)
	}
	return a.Matches(r.By)
}

func isSystemSigner(r stepRecord) bool {
	id := strings.TrimSpace(r.ByID)
	if id == "" {
		id = strings.TrimSpace(r.By)
	}
	return id == "" || strings.EqualFold(id, "system")
}

func (a GovActor) engineActor() approvalchain.Actor {
	return approvalchain.Actor{
		ID:      a.ID,
		Roles:   append([]string(nil), a.Roles...),
		Admin:   a.Admin,
		HasPerm: a.HasPerm,
	}
}

// ---------------- errors ----------------

// ErrSelfApproval: the raiser tried to sign a stage that does not allow them.
var ErrSelfApproval = errors.New("segregation of duties: the raiser of this request may not sign this stage")

// StageForbiddenError is a refused stage action: the caller lacks the stage's
// permission or holds none of its role patterns. It is a 403.
type StageForbiddenError struct {
	Chain    string
	Stage    string
	Perm     string
	Patterns []string
	// RoleDenied is set when the role patterns refused, not the permission.
	RoleDenied bool
}

func (e *StageForbiddenError) Error() string {
	if e.RoleDenied {
		return fmt.Sprintf("you do not hold the %q stage: none of your groups match its role patterns (%s); it also requires the permission %q",
			e.Stage, strings.Join(e.Patterns, ", "), e.Perm)
	}
	return fmt.Sprintf("you lack the permission %q required to act on the %q stage", e.Perm, e.Stage)
}

// Is lets callers treat it as ErrForbidden.
func (e *StageForbiddenError) Is(target error) bool { return target == ErrForbidden }

// ---------------- engine bridge ----------------

// govState rebuilds engine state from a stored workflow: the stage cursor plus
// whatever history has been recorded. Persistence keeps the projected form, so
// the engine's state is derived on each call rather than stored twice.
func govState(m *govMatrix, chainKey string, stage int, steps []stepRecord) approvalchain.State {
	s := approvalchain.New(chainKey, "", approvalchain.Options{})
	chain, ok := m.chains[chainKey]
	if !ok {
		return s
	}
	n := len(chain.Desks)
	if stage <= 0 {
		s.Status = approvalchain.StatusInFlight
		s.StageIndex = 0
		if n > 0 {
			s.Desk = approvalchain.DeskKey(chain.Desks[0].Desk)
		}
	} else if stage >= n {
		s.Status = approvalchain.StatusApproved
		s.StageIndex = n
	} else {
		s.Status = approvalchain.StatusInFlight
		s.StageIndex = stage
		s.Desk = approvalchain.DeskKey(chain.Desks[stage].Desk)
	}

	// Only the stages already completed, and blanks among them kept.
	//
	// Both halves matter. Including the trailing unfilled stages would put an
	// empty actor at the end of history, and the successive-approver rule reads
	// backwards from there — it would find a blank every time and never fire.
	// Dropping blanks among the completed stages is the opposite error: the rule
	// would reach past an unattributed stage to the human before it.
	done := stage
	if done > len(steps) {
		done = len(steps)
	}
	if done < 0 {
		done = 0
	}
	for _, st := range steps[:done] {
		actor := st.ByID
		if strings.TrimSpace(actor) == "" {
			actor = st.By
		}
		s.History = append(s.History, approvalchain.Step{
			Desk:      approvalchain.DeskKey(st.Step),
			DeskLabel: st.Step,
			Action:    approvalchain.ActionAdvance,
			Actor:     actor,
		})
	}
	return s
}

// stepRecord is the shape both PaymentStep and VariationApproval share.
type stepRecord struct {
	Step string
	By   string
	ByID string
}

func paymentSteps(in []PaymentStep) []stepRecord {
	out := make([]stepRecord, 0, len(in))
	for _, s := range in {
		out = append(out, stepRecord{Step: s.Step, By: s.By, ByID: s.ByID})
	}
	return out
}

func variationSteps(in []VariationApproval) []stepRecord {
	out := make([]stepRecord, 0, len(in))
	for _, s := range in {
		out = append(out, stepRecord{Step: s.Step, By: s.By, ByID: s.ByID})
	}
	return out
}

// govAdvance runs one engine advance for the stage the stored workflow sits
// on. It returns the desk just completed, its index, and whether that finished
// the chain.
//
// raiser, when non-nil, is the record of who raised the request (the first
// approval of a variation or requisition); desks with AllowRequester off refuse
// that person.
func govAdvance(m *govMatrix, chainKey string, stage int, steps []stepRecord, raiser *stepRecord, a GovActor) (desk GovApprovalDesk, completed int, done bool, err error) {
	chain, ok := m.chains[chainKey]
	if !ok {
		return GovApprovalDesk{}, -1, false, ErrWorkflowComplete
	}
	s := govState(m, chainKey, stage, steps)
	if s.Status != approvalchain.StatusInFlight {
		return GovApprovalDesk{}, -1, false, ErrWorkflowComplete
	}
	desk = chain.Desks[s.StageIndex]
	// Role patterns and the stage permission are the engine's.
	out, err := m.engine.Advance(s, a.engineActor(), "")
	if err != nil {
		return desk, -1, false, translateGovErr(chainKey, desk, err)
	}
	// Segregation of duties is checked here as well as in the engine, for two
	// reasons. The engine compares one identity string, while stored history
	// may name the signer by display name (every record before byId existed);
	// and the engine waives the rules for admins, which these workflows never
	// have — an admin may sign any stage, but not two in a row.
	if !desk.AllowRequester && raiser != nil && a.signed(*raiser) {
		return desk, -1, false, ErrSelfApproval
	}
	if chain.NoSuccessiveApprover && s.StageIndex > 0 && s.StageIndex-1 < len(steps) && a.signed(steps[s.StageIndex-1]) {
		return desk, -1, false, ErrSelfSuccession
	}
	return desk, s.StageIndex, out.Status == approvalchain.StatusApproved, nil
}

// govAuthorizeReject checks the actor may refuse the stage the workflow sits
// on: the same role patterns and permission as advancing it.
func govAuthorizeReject(m *govMatrix, chainKey string, stage int, steps []stepRecord, a GovActor, reason string) error {
	chain, ok := m.chains[chainKey]
	if !ok {
		return ErrWorkflowComplete
	}
	s := govState(m, chainKey, stage, steps)
	if s.Status != approvalchain.StatusInFlight {
		return ErrWorkflowComplete
	}
	desk := chain.Desks[s.StageIndex]
	if _, err := m.engine.Reject(s, a.engineActor(), reason); err != nil {
		return translateGovErr(chainKey, desk, err)
	}
	// The engine's Reject checks the role only; the stage permission gates a
	// refusal exactly as it gates an approval.
	if !a.Admin && desk.RequiredPerm != "" && (a.HasPerm == nil || !a.HasPerm(desk.RequiredPerm)) {
		return &StageForbiddenError{Chain: chainKey, Stage: desk.Label, Perm: desk.RequiredPerm}
	}
	return nil
}

// ErrReasonRequired: a rejection without a reason.
var ErrReasonRequired = errors.New("a reason is required")

// translateGovErr maps engine errors onto this package's errors.
func translateGovErr(chainKey string, desk GovApprovalDesk, err error) error {
	chainKey = BaseChainKey(chainKey)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approvalchain.ErrMissingPermission):
		return &StageForbiddenError{Chain: chainKey, Stage: desk.Label, Perm: desk.RequiredPerm}
	case errors.Is(err, approvalchain.ErrForbidden):
		return &StageForbiddenError{Chain: chainKey, Stage: desk.Label, Perm: desk.RequiredPerm,
			Patterns: desk.RolePatterns, RoleDenied: true}
	case errors.Is(err, approvalchain.ErrSelfSuccession):
		return ErrSelfSuccession
	case errors.Is(err, approvalchain.ErrSelfApproval):
		return ErrSelfApproval
	case errors.Is(err, approvalchain.ErrReasonRequired):
		return ErrReasonRequired
	default:
		return ErrWorkflowComplete
	}
}
