package controllers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/persistence"
	"github.com/alvor-technologies/iag-contract-management/internal/views"
)

// Requests: general, payment (IPC), oral-payment and equipment / vehicle
// requests, approved on the chains in the platform chain store.
//
// Reading is always on. Every write (raising, editing, and each approval verb)
// is refused with a 409 until REQUESTS_ON_PLATFORM is on: while the ERP
// monolith is live Finance approves these requests there, and the platform only
// follows its decisions (clone loader 21). The routes live under
// /v1/governance/requests, and a request is addressed by its reference
// (GREQ-0022), never by id.

// RequestsOffMessage is what every write says while the switch is off.
const RequestsOffMessage = "Requests are approved in the ERP until the switch-over. They can be read here, but not raised, edited or approved yet."

// UseRequests sets REQUESTS_ON_PLATFORM.
func (g *GovernanceController) UseRequests(on bool) { g.requestsOn = on }

// RequestsOn reports REQUESTS_ON_PLATFORM.
func (g *GovernanceController) RequestsOn() bool { return g.requestsOn }

// requestsWritable refuses a write while requests are still approved in the
// ERP, or when their chains are not stored.
func (g *GovernanceController) requestsWritable(w http.ResponseWriter) bool {
	if !g.requestsOn {
		views.Error(w, http.StatusConflict, RequestsOffMessage)
		return false
	}
	if g.gov.ChainStore() == nil {
		views.Error(w, http.StatusConflict, persistence.ErrRequestChainsNotStored.Msg)
		return false
	}
	return true
}

func writeRequestErr(w http.ResponseWriter, err error) {
	var (
		in   *models.RequestInputError
		forb *models.RequestForbiddenError
		stg  *models.StageForbiddenError
		ref  *models.RefusedError
	)
	switch {
	case errors.As(err, &in):
		views.Error(w, http.StatusBadRequest, in.Msg)
	case errors.As(err, &forb):
		views.Error(w, http.StatusForbidden, forb.Msg)
	case errors.As(err, &stg):
		views.Error(w, http.StatusForbidden, stg.Error())
	case errors.As(err, &ref):
		views.Error(w, http.StatusConflict, ref.Msg)
	case errors.Is(err, models.ErrChainVersionUnavailable):
		views.Error(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, persistence.ErrGovNotFound):
		views.Error(w, http.StatusNotFound, "request not found")
	default:
		views.WriteError(w, err)
	}
}

// requestView is a request as the screens read it: the record, who has signed,
// where it stands on its chain, and who it waits on.
type requestView struct {
	models.GovRequest
	WaitingOn string                  `json:"waitingOn"`
	Signoffs  []models.RequestSignoff `json:"signoffs"`
}

// requestDetail adds the tracker, the history and what the caller may do.
type requestDetail struct {
	requestView
	Tracker models.RequestTracker `json:"tracker"`
	History []models.RequestStep  `json:"history"`
	Actions models.RequestActions `json:"actions"`
}

func (g *GovernanceController) mayManageRequests(r *http.Request) bool {
	return g.model.HasPermissionCtx(r.Context(), models.PermManageRequests)
}

// ---- reads ----

// RequestsMeta describes what the request screens need to draw themselves: the
// categories, the chains with their desks and statuses, and whether requests
// can be acted on yet.
func (g *GovernanceController) RequestsMeta(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermViewRequests) {
		return
	}
	flows, err := g.gov.ActiveRequestFlows(r.Context())
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	type chainMeta struct {
		Key      string                   `json:"key"`
		Pinned   string                   `json:"pinned"`
		Label    string                   `json:"label"`
		Terminal string                   `json:"terminal"`
		Desks    []models.RequestDeskInfo `json:"desks"`
		Statuses []string                 `json:"statuses"`
		Handover []string                 `json:"handoverStatuses,omitempty"`
	}
	chains := make([]chainMeta, 0, len(flows))
	for _, f := range flows {
		t := models.BuildRequestTracker(f.Key, f.Chain, f.Skippable, models.ReqStatusDraft)
		cm := chainMeta{Key: models.BaseChainKey(f.Key), Pinned: f.Key, Label: f.Chain.Label, Terminal: f.Chain.Terminal(),
			Desks: t.Desks, Statuses: models.RequestStatuses(f.Chain)}
		if cm.Key == models.ChainRequestEquipment {
			cm.Handover = []string{models.ReqStatusIssued, models.ReqStatusEquipReturned}
		}
		chains = append(chains, cm)
	}
	cats := make([]map[string]string, 0, len(models.RequestCategories))
	for _, c := range models.RequestCategories {
		key, _ := models.RequestChainForCategory(c)
		cats = append(cats, map[string]string{"category": c, "chain": key})
	}
	views.JSON(w, http.StatusOK, map[string]any{
		"categories": cats,
		"chains":     chains,
		// Whether requests can be raised and approved here yet. Off: the ERP
		// still approves them and these screens are read-only.
		"requestsOnPlatform": g.requestsOn,
	})
}

func (g *GovernanceController) requestViewOf(ctx context.Context, rq models.GovRequest, flows map[string]models.RequestFlow) requestView {
	v := requestView{GovRequest: rq, Signoffs: []models.RequestSignoff{}}
	key := rq.ChainKey
	f, ok := flows[key]
	if !ok {
		var err error
		if f, err = g.gov.RequestFlowFor(ctx, &rq); err == nil {
			flows[key] = f
			ok = true
		}
	}
	if ok {
		v.WaitingOn = models.RequestWaitingOn(f.Chain, rq.Status)
		v.Signoffs = rq.Signoffs(f.Chain, nil)
	}
	return v
}

// ListRequests lists requests, newest first.
//
//	?status= ?category= ?department= ?requestedBy= ?search= ?waitingOn=<desk key>
//	?page= ?pageSize=   (default 1, 50; at most 200)
func (g *GovernanceController) ListRequests(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermViewRequests) {
		return
	}
	q := r.URL.Query()
	f := persistence.RequestFilter{
		Status: q.Get("status"), Category: q.Get("category"), Department: q.Get("department"),
		RequestedBy: q.Get("requestedBy"), Search: q.Get("search"),
	}
	f.Page, f.PageSize, _ = models.ParsePageQuery(r, 50, 200)
	if desk := strings.TrimSpace(q.Get("waitingOn")); desk != "" {
		flows, err := g.gov.ActiveRequestFlows(r.Context())
		if err != nil {
			writeRequestErr(w, err)
			return
		}
		seen := map[string]bool{}
		for _, fl := range flows {
			for i, d := range fl.Chain.Desks {
				if strings.EqualFold(string(d.Key), desk) {
					for _, s := range models.StatusesWaitingOn(fl.Chain, i) {
						if !seen[s] {
							seen[s] = true
							f.Statuses = append(f.Statuses, s)
						}
					}
				}
			}
		}
		if len(f.Statuses) == 0 {
			f.Statuses = []string{"\x00no such desk"}
		}
	}
	list, total, err := g.gov.ListRequests(r.Context(), f)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	flows := map[string]models.RequestFlow{}
	items := make([]requestView, 0, len(list))
	for _, rq := range list {
		items = append(items, g.requestViewOf(r.Context(), rq, flows))
	}
	pages := (total + f.PageSize - 1) / f.PageSize
	views.JSON(w, http.StatusOK, map[string]any{
		"items": items,
		"meta":  models.PageMeta{Page: f.Page, PageSize: f.PageSize, Total: total, TotalPages: pages},
	})
}

func (g *GovernanceController) requestDetailOf(r *http.Request, rq *models.GovRequest) (*requestDetail, error) {
	ctx := r.Context()
	flow, err := g.gov.RequestFlowFor(ctx, rq)
	if err != nil {
		return nil, err
	}
	steps, err := g.gov.RequestSteps(ctx, rq.ID)
	if err != nil {
		return nil, err
	}
	d := &requestDetail{
		requestView: requestView{GovRequest: *rq, WaitingOn: models.RequestWaitingOn(flow.Chain, rq.Status),
			Signoffs: rq.Signoffs(flow.Chain, steps)},
		Tracker: models.BuildRequestTracker(flow.Key, flow.Chain, flow.Skippable, rq.Status),
		History: steps,
	}
	actor := models.GovActorFromSession(g.model.SessionFromRequest(ctx))
	if !actor.Anonymous() {
		d.Actions = rq.ActionsFor(flow, actor, steps, g.mayManageRequests(r), time.Now().UTC())
		// Nothing can be done until the switch is on, whoever the caller is.
		if !g.requestsOn || g.gov.ChainStore() == nil {
			d.Actions = models.RequestActions{OnYourDesk: d.Actions.OnYourDesk,
				BlockedReason: RequestsOffMessage}
		}
	}
	return d, nil
}

// GetRequest returns one request with its tracker, history and what the caller
// can do with it.
func (g *GovernanceController) GetRequest(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermViewRequests) {
		return
	}
	rq, err := g.gov.GetRequest(r.Context(), pathSegmentAfter(r, "requests"), false)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	d, err := g.requestDetailOf(r, rq)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	views.JSON(w, http.StatusOK, d)
}

// RequestHistory lists what has been done to a request on the platform.
func (g *GovernanceController) RequestHistory(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(r.Context(), g.model, w, models.PermViewRequests) {
		return
	}
	rq, err := g.gov.GetRequest(r.Context(), pathSegmentAfter(r, "requests"), false)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	steps, err := g.gov.RequestSteps(r.Context(), rq.ID)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	views.JSON(w, http.StatusOK, map[string]any{"reference": rq.Reference, "items": steps})
}

// ---- writes ----

func (g *GovernanceController) respondRequest(w http.ResponseWriter, r *http.Request, status int, ref string) {
	rq, err := g.gov.GetRequest(r.Context(), ref, false)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	d, err := g.requestDetailOf(r, rq)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	views.JSON(w, status, d)
}

// CreateRequest raises a request as a Draft, pinned to the active version of
// its category's chain.
func (g *GovernanceController) CreateRequest(w http.ResponseWriter, r *http.Request) {
	if !g.requestsWritable(w) || !requirePerm(r.Context(), g.model, w, models.PermManageRequests) {
		return
	}
	var in models.GovRequestInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	actor := models.GovActorFromSession(g.model.SessionFromRequest(r.Context()))
	if in.Category == nil || models.CanonicalRequestCategory(*in.Category) == "" {
		writeRequestErr(w, &models.RequestInputError{Msg: "category is required: General, Payment (IPC), Oral payment or Equipment / vehicle"})
		return
	}
	base, _ := models.RequestChainForCategory(*in.Category)
	g.gov.RefreshChains(r.Context())
	pin, err := g.gov.PinRequestChain(r.Context(), base)
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	created, err := g.gov.CreateRequest(r.Context(), func(ref string) (models.GovRequest, error) {
		return models.NewGovRequest(ref, pin, in, actor, time.Now().UTC())
	})
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	g.respondRequest(w, r, http.StatusCreated, created.Reference)
}

// PatchRequest edits a request that is with its requester (Draft, or Returned
// for Amendment).
func (g *GovernanceController) PatchRequest(w http.ResponseWriter, r *http.Request) {
	if !g.requestsWritable(w) || !requirePerm(r.Context(), g.model, w, models.PermManageRequests) {
		return
	}
	var in models.GovRequestInput
	if err := decodeJSON(r, &in); err != nil {
		views.Error(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	ref := pathSegmentAfter(r, "requests")
	actor := models.GovActorFromSession(g.model.SessionFromRequest(r.Context()))
	err := g.gov.InTx(r.Context(), func(ctx context.Context) error {
		return g.mutateRequest(ctx, ref, "edit", actor, func(rq *models.GovRequest, f models.RequestFlow, _ []models.RequestStep, now time.Time) (models.RequestStep, error) {
			from := rq.Status
			rechain, err := rq.Edit(f, actor, in, now)
			if err != nil {
				return models.RequestStep{}, err
			}
			if rechain {
				pin, perr := g.gov.PinRequestChain(ctx, rq.ChainBase())
				if perr != nil {
					return models.RequestStep{}, perr
				}
				rq.ChainKey = pin
			}
			return models.RequestStep{Action: models.ReqActEdit, By: actor.StoredName(), ByID: actor.ID,
				FromStatus: from, ToStatus: rq.Status, At: now}, nil
		})
	})
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	g.respondRequest(w, r, http.StatusOK, ref)
}

// mutateRequest runs one verb against a locked request inside the transaction
// on ctx: it reads the request, pins it if it has no chain version, resolves
// its chain, applies fn and saves the result with its step.
func (g *GovernanceController) mutateRequest(ctx context.Context, ref, action string, actor models.GovActor,
	fn func(rq *models.GovRequest, f models.RequestFlow, steps []models.RequestStep, now time.Time) (models.RequestStep, error)) error {
	rq, err := g.gov.GetRequest(ctx, ref, true)
	if err != nil {
		return err
	}
	if _, owned := models.RequestChainForCategory(rq.Category); !owned {
		return &models.RefusedError{Msg: "Requests of type \"" + rq.Category + "\" are handled by another service."}
	}
	steps, err := g.gov.RequestSteps(ctx, rq.ID)
	if err != nil {
		return err
	}
	// A request copied in from the monolith carries no chain version: it takes
	// the active one when first acted on here. A Draft never submitted takes the
	// active one when it is submitted.
	if rq.ChainKey == "" || (action == "submit" && strings.EqualFold(strings.TrimSpace(rq.Status), models.ReqStatusDraft)) {
		pin, perr := g.gov.PinRequestChain(ctx, rq.ChainBase())
		if perr != nil {
			return perr
		}
		rq.ChainKey = pin
	}
	flow, err := g.gov.RequestFlowFor(ctx, rq)
	if err != nil {
		return err
	}
	from := rq.Status
	step, err := fn(rq, flow, steps, time.Now().UTC())
	if err != nil {
		return err
	}
	return g.gov.SaveRequest(ctx, *rq, from, &step)
}

// requestVerb serves every POST /requests/:ref/<verb>.
func (g *GovernanceController) requestVerb(w http.ResponseWriter, r *http.Request, verb string) {
	if !g.requestsWritable(w) {
		return
	}
	// Raising, submitting, cancelling and hand-over need the manage permission.
	// The desk verbs are gated by the desk's own permission, checked against the
	// pinned chain; the desk holder still needs to be able to read the request.
	need := models.PermViewRequests
	switch verb {
	case "submit", "cancel", "issue", "return":
		need = models.PermManageRequests
	}
	if !requirePerm(r.Context(), g.model, w, need) {
		return
	}
	var in models.RequestActionInput
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &in); err != nil && !errors.Is(err, io.EOF) {
			views.Error(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	ref := pathSegmentAfter(r, "requests")
	actor := models.GovActorFromSession(g.model.SessionFromRequest(r.Context()))
	if actor.Anonymous() {
		views.Error(w, http.StatusForbidden, "your session carries no email or user id, so it cannot act on a request")
		return
	}
	manage := g.mayManageRequests(r)
	err := g.gov.InTx(r.Context(), func(ctx context.Context) error {
		return g.mutateRequest(ctx, ref, verb, actor, func(rq *models.GovRequest, f models.RequestFlow, steps []models.RequestStep, now time.Time) (models.RequestStep, error) {
			switch verb {
			case "submit":
				return rq.Submit(f, actor, now)
			case "approve":
				return rq.Approve(f, actor, in, steps, now)
			case "pay":
				return rq.Pay(f, actor, in, steps, now)
			case "reject":
				return rq.Reject(f, actor, in, steps, now)
			case "amend":
				return rq.Amend(f, actor, in, manage, now)
			case "cancel":
				return rq.Cancel(f, actor, in, now)
			case "issue":
				return rq.Issue(f, actor, in, now)
			case "return":
				return rq.Return(f, actor, in, now)
			}
			return models.RequestStep{}, &models.RequestInputError{Msg: "unknown action"}
		})
	})
	if err != nil {
		writeRequestErr(w, err)
		return
	}
	g.respondRequest(w, r, http.StatusOK, ref)
}

// SubmitRequest sends a Draft, or a request Returned for Amendment, to its first desk.
func (g *GovernanceController) SubmitRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "submit")
}

// ApproveRequest approves the desk the request waits on (or, for a senior
// approver, their own later desk, skipping the ones before it).
func (g *GovernanceController) ApproveRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "approve")
}

// PayRequest is Finance confirming payment.
func (g *GovernanceController) PayRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "pay")
}

// RejectRequest rejects the request at the desk it waits on.
func (g *GovernanceController) RejectRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "reject")
}

// AmendRequest returns the request one step for amendment, or reopens a
// rejected one.
func (g *GovernanceController) AmendRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "amend")
}

// CancelRequest withdraws the request.
func (g *GovernanceController) CancelRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "cancel")
}

// IssueRequest records equipment handed over, after payment.
func (g *GovernanceController) IssueRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "issue")
}

// ReturnRequest records equipment coming back.
func (g *GovernanceController) ReturnRequest(w http.ResponseWriter, r *http.Request) {
	g.requestVerb(w, r, "return")
}
