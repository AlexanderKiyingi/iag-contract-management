package controllers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/chat"
	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/hr"
	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
	"github.com/alvor-technologies/iag-platform-go/objstore"
)

// GovernanceController serves the contract-governance domain (governance
// contracts + rich milestones) that backs the Contract Governance UI.
type GovernanceController struct {
	model  *models.Store
	gov    *persistence.GovStore
	events *events.Bus
	docs   *objstore.Presigner // nil when object storage is unconfigured
	chat   *chat.Service       // nil when chat is unconfigured
	people *hr.Directory       // nil when HR is not connected
	// requestsOn is REQUESTS_ON_PLATFORM: requests can be raised and approved
	// here. Off, the request API only reads (see governance_requests_controller.go).
	requestsOn bool
}

// ChainStore is the platform chain store when APPROVAL_CHAINS_FROM_DB is on,
// else nil. The router mounts the shared admin API only when it is set.
func (g *GovernanceController) ChainStore() *chainstore.Store { return g.gov.ChainStore() }

func NewGovernanceController(model *models.Store, gov *persistence.GovStore, bus *events.Bus, docs *objstore.Presigner, chatSvc *chat.Service) *GovernanceController {
	return &GovernanceController{model: model, gov: gov, events: bus, docs: docs, chat: chatSvc}
}

// ensureContractThread find-or-creates a contract's chat discussion thread and
// persists the conversation id back onto the contract. Runs in the background,
// best-effort, so a chat outage never blocks or fails contract creation.
// Participants seeded: the creating user and (if the contract is linked to a
// contractor with a platform login) that contractor, so they see the thread.
func (g *GovernanceController) ensureContractThread(actorUserID string, c models.GovContract) {
	if g.chat == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	seen := map[string]bool{}
	var parts []string
	add := func(uid string) {
		uid = strings.TrimSpace(uid)
		if uid != "" && !seen[uid] {
			seen[uid] = true
			parts = append(parts, uid)
		}
	}
	add(actorUserID)
	if c.ContractorID != "" {
		if k, err := g.gov.GetContractor(ctx, c.ContractorID); err == nil && k != nil {
			add(k.PlatformUserID)
		}
	}

	convID, err := g.chat.EnsureContractThread(ctx, c.ID, contractThreadTitle(c), parts)
	if err != nil {
		slog.Warn("contract chat thread create failed", "contract", c.ID, "err", err)
		return
	}
	if convID == "" {
		return
	}
	if err := g.gov.SetContractConversationID(ctx, c.ID, convID); err != nil {
		slog.Warn("persist contract conversation id failed", "contract", c.ID, "err", err)
	}
}

func contractThreadTitle(c models.GovContract) string {
	return strings.TrimSpace(strings.TrimSpace(c.Number) + " " + strings.TrimSpace(c.Name))
}

// postContractSystem posts a system line into a contract's discussion thread
// (find-or-creating it by link). Async + best-effort so it never affects the
// request; no-ops when chat is unconfigured or the contract id is empty.
func (g *GovernanceController) postContractSystem(contractID, message string) {
	if g.chat == nil || strings.TrimSpace(contractID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := g.chat.PostSystem(ctx, contractID, message); err != nil {
			slog.Warn("contract chat system post failed", "contract", contractID, "err", err)
		}
	}()
}

// ----- Contracts -----

func (g *GovernanceController) ListContracts(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.read") {
		return
	}
	list, err := g.gov.ListContracts(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

func (g *GovernanceController) GetContract(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.read") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, c)
}

func (g *GovernanceController) CreateContract(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.create") {
		return
	}
	var in models.GovContractInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		views.Error(w, http.StatusBadRequest, "name is required")
		return
	}
	// The contract number (human code) is auto-generated when left blank, so
	// staff don't have to invent one; they may still supply their own.
	number := strings.TrimSpace(in.Number)
	if number == "" {
		gen, err := g.gov.NextContractNumber(r.Context())
		if err != nil {
			views.WriteError(w, err)
			return
		}
		number = gen
	}
	status := in.Status
	if status == "" {
		status = models.GovDraft
	}
	if !status.Valid() {
		views.Error(w, http.StatusBadRequest, "invalid status")
		return
	}
	// A contract starts at the start of its lifecycle. Created further along it
	// would have skipped the approval every other contract needs.
	if status != models.GovDraft && status != models.GovUnderReview {
		views.Error(w, http.StatusUnprocessableEntity,
			"a new contract starts as Draft or Under Review; it becomes "+string(status)+" through approval")
		return
	}
	execStatus := in.ExecutionStatus
	if execStatus == "" {
		execStatus = models.ExecNotStarted
	}
	if !execStatus.Valid() {
		views.Error(w, http.StatusBadRequest, "invalid executionStatus")
		return
	}
	cur, ok := models.NormalizeCurrency(in.Currency)
	if !ok || !models.ValidRate(in.ExchangeRate) {
		views.Error(w, http.StatusBadRequest, "currency must be a three-letter code and exchangeRate zero or more")
		return
	}
	c := models.GovContract{
		ID:                models.NewGovID("GCT"),
		Number:            number,
		Name:              strings.TrimSpace(in.Name),
		Contractor:        in.Contractor,
		ContractorID:      in.ContractorID,
		ContractorContact: in.ContractorContact,
		Type:              in.Type,
		StartDate:         in.StartDate,
		EndDate:           in.EndDate,
		Location:          in.Location,
		PM:                in.PM,
		ManagerEmployeeNo: strings.TrimSpace(in.ManagerEmployeeNo),
		ManagerEmail:      strings.TrimSpace(in.ManagerEmail),
		Department:        in.Department,
		Value:             in.Value,
		Currency:          cur,
		ExchangeRate:      in.ExchangeRate,
		Retention:         in.Retention,
		Status:            status,
		ExecutionStatus:   execStatus,
		Progress:          clampProgress(in.Progress),
		Received:          in.Received,
		VariationTotal:    in.VariationTotal,
		PlannedCompletion: in.PlannedCompletion,
		PMProjectID:       strings.TrimSpace(in.PMProjectID),
		Documents:         in.Documents,
		Activity:          []models.GovActivity{{Date: nowStamp(), Actor: g.actor(r), ByID: g.raiser(r).ID, Action: "Contract created in " + string(status) + " status"}},
	}
	if strings.TrimSpace(c.PM) == "" {
		c.ManagerEmployeeNo, c.ManagerEmail = "", ""
	}
	if !validManagerEmail(c.ManagerEmail) {
		views.Error(w, http.StatusBadRequest, "managerEmail must be one email address")
		return
	}
	normalizeContractRate(&c)
	created, err := g.gov.CreateContract(r.Context(), c)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.publishStatus(r, *created, "", created.Status)
	g.publishPMProjectLink(r, *created, events.TypeContractCreated, "")
	g.syncContract(r.Context(), created.ID)
	if g.chat != nil {
		go g.ensureContractThread(g.model.SessionFromRequest(r.Context()).UserID, *created)
	}
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) PatchContract(w http.ResponseWriter, r *http.Request) {
	// Management signs contracts without being able to edit them: its approver
	// role may decide a contract under review and change nothing else.
	canUpdate := g.model.HasPermissionCtx(r.Context(), "contracts.update")
	if !canUpdate && !requirePerm(r.Context(), g.model, w, contractApprovalPerm) {
		return
	}
	existing, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	var p models.GovContractPatch
	if err := decodeJSON(r, &p); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if !canUpdate && !contractDecisionOnly(*existing, p) {
		views.WriteError(w, models.ErrForbidden)
		return
	}
	if existing.Status.Ended() && patchesTerms(*existing, p) {
		views.Error(w, http.StatusConflict, "this contract is "+strings.ToLower(string(existing.Status))+
			", so its value, dates, parties and currency can no longer change")
		return
	}

	prevStatus := existing.Status
	prevProject := existing.PMProjectID
	statusChanged := false
	var moveCurrency [2]string // {from, to} when the main currency changes
	if p.Status != nil && *p.Status != existing.Status {
		if !p.Status.Valid() {
			views.Error(w, http.StatusBadRequest, "invalid status")
			return
		}
		if !existing.Status.CanTransitionTo(*p.Status) {
			views.Error(w, http.StatusUnprocessableEntity,
				"invalid transition: "+string(existing.Status)+" → "+string(*p.Status))
			return
		}
		// Whoever created a contract does not approve it — administrators
		// included, as with every other approval here.
		if *p.Status == models.GovApproved {
			who, ok := g.approver(w, r, "")
			if !ok {
				return
			}
			if existing.CreatedBy(who) {
				views.Error(w, http.StatusForbidden, "you created this contract, so someone else has to approve it")
				return
			}
		}
		statusChanged = true
	}
	if p.ExecutionStatus != nil && *p.ExecutionStatus != "" && !p.ExecutionStatus.Valid() {
		views.Error(w, http.StatusBadRequest, "invalid executionStatus")
		return
	}
	if p.Number != nil {
		number := strings.TrimSpace(*p.Number)
		if number == "" {
			views.Error(w, http.StatusBadRequest, "number cannot be blank")
			return
		}
		if number != existing.Number {
			taken, err := g.gov.ContractNumberTaken(r.Context(), number, existing.ID)
			if err != nil {
				views.WriteError(w, err)
				return
			}
			if taken {
				views.Error(w, http.StatusConflict, "a contract with number "+number+" already exists")
				return
			}
		}
		p.Number = &number
	}

	if p.Currency != nil {
		cur, ok := models.NormalizeCurrency(*p.Currency)
		if !ok {
			views.Error(w, http.StatusBadRequest, "currency must be a three-letter code")
			return
		}
		// Value already held in that currency came from approved variations;
		// making it the main currency would leave two figures for one currency.
		if cur != "" && cur != existing.MainCurrency() {
			if _, held := existing.OtherValues[cur]; held {
				views.Error(w, http.StatusConflict, "this contract already holds "+cur+" from approved variations; it cannot also be its main currency")
				return
			}
			// Payments already raised in the old currency are on their way to
			// finance in it; relabelling the contract would strand them.
			pays, perr := g.gov.ListPayments(r.Context(), existing.ID, "")
			if perr != nil {
				views.WriteError(w, perr)
				return
			}
			for _, pay := range pays {
				if existing.EffectiveCurrency(pay.Currency) == existing.MainCurrency() {
					views.Error(w, http.StatusConflict, "payments have already been raised on this contract in "+existing.MainCurrency()+
						", so its currency can no longer change. To add value in "+cur+", approve a variation priced in "+cur+".")
					return
				}
			}
			moveCurrency = [2]string{existing.MainCurrency(), cur}
		}
		p.Currency = &cur
	}
	if p.ExchangeRate != nil && !models.ValidRate(*p.ExchangeRate) {
		views.Error(w, http.StatusBadRequest, "exchangeRate must be zero or more")
		return
	}

	if p.ManagerEmail != nil && !validManagerEmail(strings.TrimSpace(*p.ManagerEmail)) {
		views.Error(w, http.StatusBadRequest, "managerEmail must be one email address")
		return
	}

	before := *existing
	applyContractPatch(existing, p)
	// A renewal overwrites the end date and the value, and the old term was
	// then nowhere. A draft is still being written, so its edits are not kept.
	if prevStatus != models.GovDraft {
		if changed := termChanges(before, *existing); changed != "" {
			existing.Activity = append(existing.Activity, models.GovActivity{
				Date: nowStamp(), Actor: g.actor(r), ByID: g.raiser(r).ID, Action: changed,
			})
		}
	}
	if statusChanged {
		existing.Activity = append(existing.Activity, models.GovActivity{
			Date: nowStamp(), Actor: g.actor(r), ByID: g.raiser(r).ID,
			Action: "Status changed: " + string(prevStatus) + " → " + string(existing.Status),
		})
	}
	// A currency change moves the milestones priced in the old main currency
	// with it, in the same transaction, so none is left in a currency the
	// contract no longer holds.
	var updated *models.GovContract
	err = g.gov.InTx(r.Context(), func(ctx context.Context) error {
		u, uerr := g.gov.UpdateContract(ctx, *existing)
		if uerr != nil {
			return uerr
		}
		updated = u
		if moveCurrency[1] != "" {
			return g.gov.MoveMilestoneCurrency(ctx, existing.ID, moveCurrency[0], moveCurrency[1])
		}
		return nil
	})
	if err != nil {
		views.WriteError(w, err)
		return
	}
	if moveCurrency[1] != "" {
		for i := range existing.Milestones {
			if existing.Milestones[i].Currency == "" || strings.EqualFold(existing.Milestones[i].Currency, moveCurrency[0]) {
				existing.Milestones[i].Currency = moveCurrency[1]
			}
		}
	}
	updated.Milestones = existing.Milestones
	if statusChanged {
		g.publishStatus(r, *updated, prevStatus, updated.Status)
	}
	// Keep the PM project link in sync (name/status/link changes); the consumer
	// upserts the contract onto its project, and detaches it from the project
	// it left when the link moved or was removed.
	g.publishPMProjectLink(r, *updated, events.TypeContractUpdated, prevProject)
	g.syncContract(r.Context(), updated.ID)
	if statusChanged {
		g.postContractSystem(updated.ID,
			"Status changed: "+string(prevStatus)+" → "+string(updated.Status)+" (by "+g.actor(r)+")")
	}
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) DeleteContract(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.delete") {
		return
	}
	id := pathSegmentAfter(r, "contracts")
	// Load first so we can tell the PM service to detach the contract from its
	// project (best-effort; a missing contract just yields no event).
	existing, _ := g.gov.GetContract(r.Context(), id)
	if g.handleErr(w, g.gov.DeleteContract(r.Context(), id)) {
		return
	}
	if existing != nil {
		g.publishPMProjectLink(r, *existing, events.TypeContractDeleted, "")
		g.syncContractRemoved(r.Context(), *existing)
	}
	views.NoContent(w)
}

// ----- Milestones -----

func (g *GovernanceController) ListMilestones(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "milestones.read") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": c.Milestones})
}

// ListAllMilestones returns every milestone across the portfolio (one
// round-trip), so the frontend portfolio page needn't fan out per contract.
func (g *GovernanceController) ListAllMilestones(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "milestones.read") {
		return
	}
	list, err := g.gov.ListAllMilestones(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"items": list})
}

// Counts serves the server-computed governance nav badge numbers.
func (g *GovernanceController) Counts(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "contracts.read") {
		return
	}
	counts, err := g.gov.Counts(r.Context())
	if err != nil {
		views.WriteError(w, err)
		return
	}
	views.JSON(w, http.StatusOK, counts)
}

func (g *GovernanceController) CreateMilestone(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "milestones.create") {
		return
	}
	c, err := g.gov.GetContract(r.Context(), pathSegmentAfter(r, "contracts"))
	if g.handleErr(w, err) {
		return
	}
	var in models.GovMilestoneInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		views.Error(w, http.StatusBadRequest, "name is required")
		return
	}
	status := in.Status
	if status == "" {
		status = models.MSPending
	}
	if !models.ValidMilestoneStatus(status) {
		views.Error(w, http.StatusBadRequest, "invalid milestone status")
		return
	}
	cur, ok := models.NormalizeCurrency(in.Currency)
	if !ok {
		views.Error(w, http.StatusBadRequest, "currency must be a three-letter code")
		return
	}
	if !c.Holds(cur) {
		views.Error(w, http.StatusConflict, noValueIn(*c, cur))
		return
	}
	m := models.GovMilestone{
		ID: models.NewGovID("GMS"), ContractID: c.ID, Name: strings.TrimSpace(in.Name),
		Value: in.Value, Currency: c.EffectiveCurrency(cur), TargetDate: in.TargetDate, Status: status,
		Scope: in.Scope, Deliverables: in.Deliverables, Checklist: in.Checklist,
		Docs: in.Docs, Comments: in.Comments,
	}
	created, err := g.gov.CreateMilestone(r.Context(), m)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.syncContract(r.Context(), created.ContractID)
	views.JSON(w, http.StatusCreated, created)
}

func (g *GovernanceController) PatchMilestone(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "milestones.update") {
		return
	}
	existing, err := g.gov.GetMilestone(r.Context(), lastPathSegment(r))
	if g.handleErr(w, err) {
		return
	}
	from := existing.ContractID
	var p models.GovMilestonePatch
	if err := decodeJSON(r, &p); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if p.Status != nil && !models.ValidMilestoneStatus(*p.Status) {
		views.Error(w, http.StatusBadRequest, "invalid milestone status")
		return
	}
	if p.ContractID != nil && strings.TrimSpace(*p.ContractID) != existing.ContractID {
		target := strings.TrimSpace(*p.ContractID)
		if target == "" {
			views.Error(w, http.StatusBadRequest, "contractId cannot be cleared")
			return
		}
		if _, err := g.gov.GetContract(r.Context(), target); err != nil {
			views.Error(w, http.StatusBadRequest, "contractId does not name a contract")
			return
		}
		existing.ContractID = target
	}
	if p.Currency != nil {
		cur, ok := models.NormalizeCurrency(*p.Currency)
		if !ok {
			views.Error(w, http.StatusBadRequest, "currency must be a three-letter code")
			return
		}
		c, err := g.gov.GetContract(r.Context(), existing.ContractID)
		if g.handleErr(w, err) {
			return
		}
		cur = c.EffectiveCurrency(cur)
		if cur != c.EffectiveCurrency(existing.Currency) {
			if pay, err := g.gov.GetPaymentByMilestone(r.Context(), existing.ID); err == nil && pay != nil {
				views.Error(w, http.StatusConflict, "this payment is already raised in "+c.EffectiveCurrency(pay.Currency)+"; its currency can no longer change")
				return
			}
			if !c.Holds(cur) {
				views.Error(w, http.StatusConflict, noValueIn(*c, cur))
				return
			}
		}
		existing.Currency = cur
	}
	applyMilestonePatch(existing, p)
	updated, err := g.gov.UpdateMilestone(r.Context(), *existing)
	if err != nil {
		views.WriteError(w, err)
		return
	}
	g.syncContract(r.Context(), updated.ContractID)
	if from != updated.ContractID {
		g.syncContract(r.Context(), from)
	}
	views.JSON(w, http.StatusOK, updated)
}

func (g *GovernanceController) DeleteMilestone(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, "milestones.delete") {
		return
	}
	// Read first: the contract it was on is told, and the row is about to go.
	existing, _ := g.gov.GetMilestone(r.Context(), lastPathSegment(r))
	if g.handleErr(w, g.gov.DeleteMilestone(r.Context(), lastPathSegment(r))) {
		return
	}
	if existing != nil {
		g.syncContract(r.Context(), existing.ContractID)
	}
	views.NoContent(w)
}

// ----- helpers -----

func (g *GovernanceController) handleErr(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, persistence.ErrGovNotFound) {
		views.Error(w, http.StatusNotFound, "not found")
		return true
	}
	var refused *models.RefusedError
	if errors.As(err, &refused) {
		views.Error(w, http.StatusConflict, refused.Msg)
		return true
	}
	if errors.Is(err, persistence.ErrGovInUse) {
		views.Error(w, http.StatusConflict, "still referenced by contracts or valuations; remove those first")
		return true
	}
	views.WriteError(w, err)
	return true
}

func (g *GovernanceController) publishStatus(r *http.Request, c models.GovContract, prev, next models.GovStatus) {
	if g.events == nil {
		return
	}
	g.events.PublishCommercial(r.Context(), "contracts.governance.status_changed", map[string]any{
		"id":             c.ID,
		"number":         c.Number,
		"name":           c.Name,
		"previousStatus": string(prev),
		"status":         string(next),
		"value":          c.Value,
		"department":     c.Department,
	}, c.Number)
	if next == models.GovUnderReview {
		vars := map[string]string{
			"Title": "Contract " + c.Number + " needs approval",
			"Body": "Contract " + c.Number + " (" + strings.TrimSpace(c.Name) + "), " + amountIn(c.MainCurrency(), c.Value) +
				", is waiting for approval. Someone other than the person who created it has to approve it.",
		}
		g.events.PublishAlertTo(r.Context(), "", models.ContractApprovalAudience, events.DefaultNotifyRecipient(), "approval.pending", vars, c.ID)
		g.tellManager(r.Context(), &c, "approval.pending", vars, c.ID)
	}
	// The outcome of that approval: signed off, or sent back to be corrected.
	if prev == models.GovUnderReview && (next == models.GovApproved || next == models.GovDraft) {
		outcome := "approved"
		if next == models.GovDraft {
			outcome = "sent back to draft"
		}
		g.notifyGovDecision(r.Context(), "Contract "+c.Number, c.ID, outcome, "", &c)
	}
}

// publishPMProjectLink emits a project-management-consumable contract lifecycle
// event so the PM service can attach/detach this contract on its parent project.
// It reuses the legacy contracts.contract.* event types (the PM consumer keys on
// pmProjectId) and fires when the contract is linked to a project, or was until
// this change (prevProject): then pmProjectId is the new project ("" when
// unlinked) and previousPmProjectId the one it left, so PM can detach it there.
func (g *GovernanceController) publishPMProjectLink(r *http.Request, c models.GovContract, eventType, prevProject string) {
	now, prev := strings.TrimSpace(c.PMProjectID), strings.TrimSpace(prevProject)
	if g.events == nil || (now == "" && prev == "") {
		return
	}
	data := map[string]any{
		"no":          c.Number,
		"name":        c.Name,
		"status":      string(c.Status),
		"pmProjectId": c.PMProjectID,
		"contractId":  c.ID,
		"value":       c.Value,
		"currency":    contractCurrency(c.Currency),
		// What approved variations added in other currencies, so the project
		// shows the whole contract, not only its main-currency value.
		"otherValues": otherValuesOrEmpty(c.OtherValues),
		"managerName": strings.TrimSpace(c.PM),
	}
	if prev != "" && prev != now {
		data["previousPmProjectId"] = prev
	}
	g.events.PublishCommercial(r.Context(), eventType, data, c.ID)
}

func nowStamp() string { return time.Now().UTC().Format("02 Jan 2006 15:04") }

// contractApprovalPerm lets Management decide a contract under review. It is the
// permission Management already signs requests with, so its approver role needs
// no new grant.
const contractApprovalPerm = "contracts.approve_requisition_management"

// contractDecisionOnly reports whether p does nothing but approve, or send back
// to draft, a contract under review.
func contractDecisionOnly(c models.GovContract, p models.GovContractPatch) bool {
	if c.Status != models.GovUnderReview || p.Status == nil ||
		(*p.Status != models.GovApproved && *p.Status != models.GovDraft) {
		return false
	}
	p.Status = nil
	return p == models.GovContractPatch{}
}

// patchesTerms reports whether p changes what was agreed. Restating a term as
// it stands is not a change, and documents may still be added to an ended
// contract.
func patchesTerms(c models.GovContract, p models.GovContractPatch) bool {
	n := c
	applyContractPatch(&n, p)
	return n.Number != c.Number || n.Name != c.Name || n.Type != c.Type ||
		n.Contractor != c.Contractor || n.ContractorID != c.ContractorID ||
		n.StartDate != c.StartDate || n.EndDate != c.EndDate ||
		n.Value != c.Value || n.Retention != c.Retention || n.VariationTotal != c.VariationTotal ||
		n.MainCurrency() != c.MainCurrency() || n.ExchangeRate != c.ExchangeRate
}

// termChanges words what changed in a contract's dates and value, old → new, or
// "" when neither moved.
func termChanges(before, after models.GovContract) string {
	shown := func(v string) string {
		if v == "" {
			return "not set"
		}
		return v
	}
	var parts []string
	add := func(name, was, is string) {
		if was != is {
			parts = append(parts, name+" "+shown(was)+" → "+shown(is))
		}
	}
	add("start date", before.StartDate, after.StartDate)
	add("end date", before.EndDate, after.EndDate)
	add("value", before.MainCurrency()+" "+groupThousands(before.Value), after.MainCurrency()+" "+groupThousands(after.Value))
	if len(parts) == 0 {
		return ""
	}
	return "Terms changed: " + strings.Join(parts, "; ")
}

// groupThousands writes 1250000 as 1,250,000.
func groupThousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	sign := ""
	if n < 0 {
		sign, s = "-", s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return sign + s
}

func applyContractPatch(c *models.GovContract, p models.GovContractPatch) {
	if p.Number != nil {
		c.Number = *p.Number
	}
	if p.Name != nil {
		c.Name = *p.Name
	}
	if p.Contractor != nil {
		c.Contractor = *p.Contractor
	}
	if p.ContractorContact != nil {
		c.ContractorContact = *p.ContractorContact
	}
	if p.Type != nil {
		c.Type = *p.Type
	}
	if p.StartDate != nil {
		c.StartDate = *p.StartDate
	}
	if p.EndDate != nil {
		c.EndDate = *p.EndDate
	}
	if p.Location != nil {
		c.Location = *p.Location
	}
	applyManagerPatch(c, p)
	if p.Department != nil {
		c.Department = *p.Department
	}
	if p.Value != nil {
		c.Value = *p.Value
	}
	if p.Currency != nil {
		c.Currency = strings.ToUpper(strings.TrimSpace(*p.Currency))
	}
	if p.ExchangeRate != nil {
		c.ExchangeRate = *p.ExchangeRate
	}
	normalizeContractRate(c)
	if p.Retention != nil {
		c.Retention = *p.Retention
	}
	if p.Status != nil {
		c.Status = *p.Status
	}
	if p.ContractorID != nil {
		c.ContractorID = *p.ContractorID
	}
	if p.ExecutionStatus != nil {
		c.ExecutionStatus = *p.ExecutionStatus
	}
	if p.Progress != nil {
		c.Progress = clampProgress(*p.Progress)
	}
	if p.Received != nil {
		c.Received = *p.Received
	}
	if p.VariationTotal != nil {
		c.VariationTotal = *p.VariationTotal
	}
	if p.PlannedCompletion != nil {
		c.PlannedCompletion = *p.PlannedCompletion
	}
	if p.PMProjectID != nil {
		c.PMProjectID = strings.TrimSpace(*p.PMProjectID)
	}
	if p.Documents != nil {
		c.Documents = *p.Documents
	}
}

// clampProgress bounds a progress percentage to [0, 100].
func clampProgress(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func applyMilestonePatch(m *models.GovMilestone, p models.GovMilestonePatch) {
	if p.Name != nil {
		m.Name = *p.Name
	}
	if p.Value != nil {
		m.Value = *p.Value
	}
	if p.TargetDate != nil {
		m.TargetDate = *p.TargetDate
	}
	if p.Status != nil {
		m.Status = *p.Status
	}
	if p.Scope != nil {
		m.Scope = *p.Scope
	}
	if p.Deliverables != nil {
		m.Deliverables = *p.Deliverables
	}
	if p.Checklist != nil {
		m.Checklist = *p.Checklist
	}
	if p.Docs != nil {
		m.Docs = *p.Docs
	}
	if p.Comments != nil {
		m.Comments = *p.Comments
	}
	if p.Inspection != nil {
		m.Inspection = p.Inspection
	}
	if p.CompletionReport != nil {
		m.CompletionReport = p.CompletionReport
	}
}

// normalizeContractRate keeps a base-currency contract's rate at 1. Any other
// currency keeps what the user set; 0 means no rate yet, never 1:1.
func normalizeContractRate(c *models.GovContract) {
	if c.MainCurrency() == models.BaseCurrency {
		c.ExchangeRate = 1
	}
}

// noValueIn explains why a payment line cannot be in cur.
func noValueIn(c models.GovContract, cur string) string {
	return "contract " + c.Number + " has no value in " + c.EffectiveCurrency(cur) +
		"; its value is in " + c.MainCurrency() + ". Approve a variation priced in " + c.EffectiveCurrency(cur) + " first."
}

// otherValuesOrEmpty keeps the event field an object ({}), never null.
func otherValuesOrEmpty(m map[string]int64) map[string]int64 {
	if m == nil {
		return map[string]int64{}
	}
	return m
}
