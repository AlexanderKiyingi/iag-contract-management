package persistence

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

// Requests: gov_general_requests (migration 020, extended by 036) and the
// steps taken on them (gov_request_steps). One table serves every request type;
// the category picks the chain.

// grCols is the column list of every read, in the order scanGovRequest reads it.
const grCols = `id::text, reference, subject, category, department, description, priority, status,
	amount::float8, currency, requested_by, approver,
	COALESCE(to_char(needed_by, 'YYYY-MM-DD'), ''), COALESCE(to_char(request_date, 'YYYY-MM-DD'), ''),
	project_name, phase, payee, request_type, COALESCE(to_char(return_on, 'YYYY-MM-DD'), ''), notes,
	created_by, created_by_id, submitted_at,
	approved_by_pm, approved_by_pm_at, approved_by_gm, approved_by_gm_at,
	approved_by_accounts, approved_by_accounts_at, approved_by_csoo, approved_by_csoo_at,
	approved_by_cfo, approved_by_cfo_at, approved_by_ceo, approved_by_ceo_at,
	paid_by, paid_at, payment_reference, settled_without_payment,
	rejected_by, rejected_at, rejection_reason,
	amended_by, amended_at, amendment_reason, amended_return_to, original_amount::float8,
	skipped_steps, skipped_by, skipped_by_step, skipped_at, skipped_reason,
	admin_override_by, admin_override_step, admin_override_action, admin_override_at,
	COALESCE(to_char(issued_on, 'YYYY-MM-DD'), ''), issued_by, COALESCE(to_char(returned_on, 'YYYY-MM-DD'), ''),
	chain_key, created_at, updated_at, platform_edited_at`

func scanGovRequest(row pgx.Row) (*models.GovRequest, error) {
	var r models.GovRequest
	err := row.Scan(&r.ID, &r.Reference, &r.Subject, &r.Category, &r.Department, &r.Description, &r.Priority, &r.Status,
		&r.Amount, &r.Currency, &r.RequestedBy, &r.Approver,
		&r.NeededBy, &r.RequestDate,
		&r.Project, &r.Phase, &r.Payee, &r.RequestType, &r.ReturnOn, &r.Notes,
		&r.CreatedBy, &r.CreatedByID, &r.SubmittedAt,
		&r.ApprovedByPM, &r.ApprovedByPMAt, &r.ApprovedByGM, &r.ApprovedByGMAt,
		&r.ApprovedByAccounts, &r.ApprovedByAccountsAt, &r.ApprovedByCSOO, &r.ApprovedByCSOOAt,
		&r.ApprovedByCFO, &r.ApprovedByCFOAt, &r.ApprovedByCEO, &r.ApprovedByCEOAt,
		&r.PaidBy, &r.PaidAt, &r.PaymentReference, &r.SettledWithoutPayment,
		&r.RejectedBy, &r.RejectedAt, &r.RejectionReason,
		&r.AmendedBy, &r.AmendedAt, &r.AmendmentReason, &r.AmendedReturnTo, &r.OriginalAmount,
		&r.SkippedSteps, &r.SkippedBy, &r.SkippedByStep, &r.SkippedAt, &r.SkippedReason,
		&r.AdminOverrideBy, &r.AdminOverrideStep, &r.AdminOverrideAction, &r.AdminOverrideAt,
		&r.IssuedOn, &r.IssuedBy, &r.ReturnedOn,
		&r.ChainKey, &r.CreatedAt, &r.UpdatedAt, &r.PlatformEditedAt)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// govRequestKey normalises a reference typed by hand.
func govRequestKey(ref string) string { return strings.ToUpper(strings.TrimSpace(ref)) }

// GetRequest reads a request by reference. forUpdate locks the row for the
// transaction on ctx (InTx).
func (s *GovStore) GetRequest(ctx context.Context, ref string, forUpdate bool) (*models.GovRequest, error) {
	q := `SELECT ` + grCols + ` FROM gov_general_requests WHERE upper(reference) = $1`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	r, err := scanGovRequest(s.queryRow(ctx, q, govRequestKey(ref)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return r, err
}

// RequestFilter narrows the request list.
type RequestFilter struct {
	Status      string
	Category    string
	Department  string
	RequestedBy string
	Search      string
	// Statuses, when set, restricts to these statuses (the "waiting on" filter).
	Statuses []string
	Page     int
	PageSize int
}

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ListRequests reads one page of the requests this service owns (not the
// material, fuel, trip, maintenance and leave ones other services own) and the
// total that match.
func (s *GovStore) ListRequests(ctx context.Context, f RequestFilter) ([]models.GovRequest, int, error) {
	where := []string{`lower(btrim(category)) <> ALL($1)`}
	args := []any{models.RequestExcludedCategories}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "$$", fmt.Sprintf("$%d", len(args))))
	}
	if v := strings.TrimSpace(f.Status); v != "" {
		add(`lower(btrim(status)) = lower($$)`, v)
	}
	if len(f.Statuses) > 0 {
		lc := make([]string, len(f.Statuses))
		for i, v := range f.Statuses {
			lc[i] = strings.ToLower(strings.TrimSpace(v))
		}
		add(`lower(btrim(status)) = ANY($$)`, lc)
	}
	if v := strings.TrimSpace(f.Category); v != "" {
		add(`lower(btrim(category)) = lower($$)`, models.CanonicalOrRaw(v))
	}
	if v := strings.TrimSpace(f.Department); v != "" {
		add(`lower(btrim(department)) = lower($$)`, v)
	}
	if v := strings.TrimSpace(f.RequestedBy); v != "" {
		add(`lower(btrim(requested_by)) = lower($$)`, v)
	}
	if v := strings.TrimSpace(f.Search); v != "" {
		add(`(reference ILIKE $$ OR subject ILIKE $$ OR description ILIKE $$ OR requested_by ILIKE $$ OR department ILIKE $$ OR payee ILIKE $$ OR project_name ILIKE $$)`,
			"%"+likeEscape(v)+"%")
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := s.queryRow(ctx, `SELECT count(*) FROM gov_general_requests WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	size, page := f.PageSize, f.Page
	if size < 1 {
		size = 50
	}
	if page < 1 {
		page = 1
	}
	args = append(args, size, (page-1)*size)
	rows, err := s.query(ctx, fmt.Sprintf(`SELECT `+grCols+` FROM gov_general_requests WHERE `+cond+
		` ORDER BY created_at DESC, reference DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []models.GovRequest{}
	for rows.Next() {
		r, err := scanGovRequest(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *r)
	}
	return out, total, rows.Err()
}

// RequestSteps lists what has been done to a request on the platform, oldest
// first. requestID is the row key (models.GovRequest.ID).
func (s *GovStore) RequestSteps(ctx context.Context, requestID string) ([]models.RequestStep, error) {
	rows, err := s.query(ctx, `
		SELECT id, action, desk, desk_label, by_name, by_id, by_role, comment, override, skipped,
		       from_status, to_status, standing, at
		  FROM gov_request_steps WHERE request_id = $1 ORDER BY id`, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.RequestStep{}
	for rows.Next() {
		var st models.RequestStep
		if err := rows.Scan(&st.ID, &st.Action, &st.Desk, &st.DeskLabel, &st.By, &st.ByID, &st.ByRole, &st.Comment,
			&st.Override, &st.Skipped, &st.FromStatus, &st.ToStatus, &st.Standing, &st.At); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// nextRequestReference is the next GREQ-NNNN. Callers hold the reference lock.
func (s *GovStore) nextRequestReference(ctx context.Context) (string, error) {
	var n int
	err := s.queryRow(ctx, `
		SELECT COALESCE(MAX(CAST(substring(reference from '^GREQ-([0-9]+)$') AS INTEGER)), 0)
		  FROM gov_general_requests WHERE reference ~ '^GREQ-[0-9]+$'`).Scan(&n)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("GREQ-%04d", n+1), nil
}

// CreateRequest raises a request: it takes the next reference and stores the
// built request with its first step, in one transaction. build receives the
// reference and returns the request to store.
func (s *GovStore) CreateRequest(ctx context.Context, build func(reference string) (models.GovRequest, error)) (*models.GovRequest, error) {
	var out *models.GovRequest
	err := s.InTx(ctx, func(ctx context.Context) error {
		if err := s.exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gov_general_requests.reference'))`); err != nil {
			return err
		}
		ref, err := s.nextRequestReference(ctx)
		if err != nil {
			return err
		}
		r, err := build(ref)
		if err != nil {
			return err
		}
		r.ID = uuid.NewString()
		if err := s.exec(ctx, `
			INSERT INTO gov_general_requests (id, reference, subject, category, status, created_by, created_by_id, chain_key)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			r.ID, r.Reference, r.Subject, r.Category, r.Status, r.CreatedBy, r.CreatedByID, r.ChainKey); err != nil {
			return err
		}
		step := models.RequestStep{Action: models.ReqActCreate, By: r.CreatedBy, ByID: r.CreatedByID,
			ToStatus: r.Status, At: time.Now().UTC()}
		if err := s.SaveRequest(ctx, r, r.Status, &step); err != nil {
			return err
		}
		got, err := s.GetRequest(ctx, r.Reference, false)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	return out, err
}

// SaveRequest writes a request's mutable fields and the step that caused them.
// fromStatus is the status the caller read: if the request moved since, nothing
// is written and ErrGovStale comes back, so one desk is cleared once however
// many clicks arrive together. Every write marks the row as the platform's
// (platform_edited_at), which keeps the monolith loader away from it.
func (s *GovStore) SaveRequest(ctx context.Context, r models.GovRequest, fromStatus string, step *models.RequestStep) error {
	type col struct {
		name string
		val  any
		date bool
	}
	cols := []col{
		{"subject", r.Subject, false}, {"category", r.Category, false}, {"department", r.Department, false},
		{"description", r.Description, false}, {"priority", r.Priority, false}, {"status", r.Status, false},
		{"amount", r.Amount, false}, {"currency", r.Currency, false}, {"requested_by", r.RequestedBy, false},
		{"approver", r.Approver, false}, {"needed_by", r.NeededBy, true}, {"request_date", r.RequestDate, true},
		{"project_name", r.Project, false}, {"phase", r.Phase, false}, {"payee", r.Payee, false},
		{"request_type", r.RequestType, false}, {"return_on", r.ReturnOn, true}, {"notes", r.Notes, false},
		{"submitted_at", r.SubmittedAt, false},
		{"approved_by_pm", r.ApprovedByPM, false}, {"approved_by_pm_at", r.ApprovedByPMAt, false},
		{"approved_by_gm", r.ApprovedByGM, false}, {"approved_by_gm_at", r.ApprovedByGMAt, false},
		{"approved_by_accounts", r.ApprovedByAccounts, false}, {"approved_by_accounts_at", r.ApprovedByAccountsAt, false},
		{"approved_by_csoo", r.ApprovedByCSOO, false}, {"approved_by_csoo_at", r.ApprovedByCSOOAt, false},
		{"approved_by_cfo", r.ApprovedByCFO, false}, {"approved_by_cfo_at", r.ApprovedByCFOAt, false},
		{"approved_by_ceo", r.ApprovedByCEO, false}, {"approved_by_ceo_at", r.ApprovedByCEOAt, false},
		{"paid_by", r.PaidBy, false}, {"paid_at", r.PaidAt, false},
		{"payment_reference", r.PaymentReference, false}, {"settled_without_payment", r.SettledWithoutPayment, false},
		{"rejected_by", r.RejectedBy, false}, {"rejected_at", r.RejectedAt, false}, {"rejection_reason", r.RejectionReason, false},
		{"amended_by", r.AmendedBy, false}, {"amended_at", r.AmendedAt, false},
		{"amendment_reason", r.AmendmentReason, false}, {"amended_return_to", r.AmendedReturnTo, false},
		{"original_amount", r.OriginalAmount, false},
		{"skipped_steps", r.SkippedSteps, false}, {"skipped_by", r.SkippedBy, false},
		{"skipped_by_step", r.SkippedByStep, false}, {"skipped_at", r.SkippedAt, false}, {"skipped_reason", r.SkippedReason, false},
		{"admin_override_by", r.AdminOverrideBy, false}, {"admin_override_step", r.AdminOverrideStep, false},
		{"admin_override_action", r.AdminOverrideAction, false}, {"admin_override_at", r.AdminOverrideAt, false},
		{"issued_on", r.IssuedOn, true}, {"issued_by", r.IssuedBy, false}, {"returned_on", r.ReturnedOn, true},
		{"chain_key", r.ChainKey, false},
	}
	sets := make([]string, 0, len(cols)+2)
	args := []any{r.ID, fromStatus}
	for _, c := range cols {
		args = append(args, c.val)
		ph := fmt.Sprintf("$%d", len(args))
		if c.date {
			ph = "NULLIF(" + ph + ",'')::date"
		}
		sets = append(sets, c.name+" = "+ph)
	}
	sets = append(sets, "updated_at = now()", "platform_edited_at = now()")
	run := func(ctx context.Context) error {
		var n int
		if err := s.queryRow(ctx, `UPDATE gov_general_requests SET `+strings.Join(sets, ", ")+
			` WHERE id = $1 AND status = $2 RETURNING 1`, args...).Scan(&n); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrGovStale
			}
			return err
		}
		if step == nil {
			return nil
		}
		if len(step.Undoes) > 0 {
			if err := s.exec(ctx, `UPDATE gov_request_steps SET standing = FALSE WHERE request_id = $1 AND desk = ANY($2) AND standing`,
				r.ID, step.Undoes); err != nil {
				return err
			}
		}
		at := step.At
		if at.IsZero() {
			at = time.Now().UTC()
		}
		return s.exec(ctx, `
			INSERT INTO gov_request_steps (request_id, reference, action, desk, desk_label, by_name, by_id, by_role,
				comment, override, skipped, from_status, to_status, standing, at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
			r.ID, r.Reference, step.Action, step.Desk, step.DeskLabel, step.By, step.ByID, step.ByRole,
			step.Comment, step.Override, step.Skipped, step.FromStatus, step.ToStatus, step.Standing, at)
	}
	return s.InTxJoin(ctx, run)
}

// InTxJoin runs fn on the transaction already on ctx, or in a new one.
func (s *GovStore) InTxJoin(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := outbox.TxFrom(ctx); ok {
		return fn(ctx)
	}
	return s.InTx(ctx, fn)
}

// ---- chains ----

// requestEngine is the engine request flows read: the chain store's when
// chains are stored (every pinned version), else the built-in chains.
func (s *GovStore) requestEngine(ctx context.Context) (*approvalchain.Engine, error) {
	if st := s.ChainStore(); st != nil {
		return st.Engine(ctx)
	}
	return builtinRequestEngine, nil
}

var builtinRequestEngine = models.DefaultRequestEngine()

// RequestFlowFor resolves a request against the chain version it is pinned to.
// A request with no pin (copied in from the monolith) follows the chain's
// active version.
func (s *GovStore) RequestFlowFor(ctx context.Context, r *models.GovRequest) (models.RequestFlow, error) {
	base, owned := models.RequestChainForCategory(r.Category)
	if !owned {
		return models.RequestFlow{}, &models.RefusedError{Msg: fmt.Sprintf(
			"Requests of type %q are handled by another service.", r.Category)}
	}
	key := strings.TrimSpace(r.ChainKey)
	if key == "" || models.BaseChainKey(key) != base {
		key = base
	}
	return s.flowFor(ctx, key)
}

func (s *GovStore) flowFor(ctx context.Context, key string) (models.RequestFlow, error) {
	eng, err := s.requestEngine(ctx)
	if err != nil {
		return models.RequestFlow{}, err
	}
	chain, ok := eng.Registry().Get(key)
	if !ok && s.ChainStore() == nil {
		// Chains are not stored: a pin left from when they were is read as the
		// chain's built-in form.
		key = models.BaseChainKey(key)
		chain, ok = eng.Registry().Get(key)
	}
	if !ok {
		return models.RequestFlow{}, fmt.Errorf("%w (%s)", models.ErrChainVersionUnavailable, key)
	}
	skip := models.DefaultRequestSkippable()
	if st := s.ChainStore(); st != nil {
		list, err := st.Skippable(ctx, key)
		if err != nil {
			return models.RequestFlow{}, err
		}
		skip = map[string]bool{}
		for _, k := range list {
			skip[k] = true
		}
	}
	return models.RequestFlow{Key: key, Chain: chain, Engine: eng, Skippable: skip}, nil
}

// ActiveRequestFlows are the request chains as they stand now (each chain's
// active version), in display order.
func (s *GovStore) ActiveRequestFlows(ctx context.Context) ([]models.RequestFlow, error) {
	out := make([]models.RequestFlow, 0, len(models.RequestChainKeys))
	for _, key := range models.RequestChainKeys {
		f, err := s.flowFor(ctx, key)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// ErrRequestChainsNotStored: requests cannot be written because the chains they
// walk are not in the chain store.
var ErrRequestChainsNotStored = &models.RefusedError{Msg: "Requests need the stored approval chains (APPROVAL_CHAINS_FROM_DB) before they can be raised or approved here."}

// PinRequestChain is the pinned key a request of this chain raised now stores:
// the chain's active version.
func (s *GovStore) PinRequestChain(ctx context.Context, base string) (string, error) {
	st := s.ChainStore()
	if st == nil {
		return "", ErrRequestChainsNotStored
	}
	return st.Pin(ctx, base)
}

// PinOpenRequests pins the requests still being approved that carry no chain
// version (copied in from the monolith) to the active version of their chain,
// so a later chain change leaves them alone. It does not touch updated_at or
// platform_edited_at: it records which chain version the request walks from now
// on, not an edit. Called at startup when requests are on the platform.
func (s *GovStore) PinOpenRequests(ctx context.Context) (int64, error) {
	st := s.ChainStore()
	if st == nil {
		return 0, ErrRequestChainsNotStored
	}
	pins := map[string]string{}
	for _, key := range models.RequestChainKeys {
		p, err := st.Pin(ctx, key)
		if err != nil {
			return 0, err
		}
		pins[key] = p
	}
	rows, err := s.query(ctx, `SELECT id::text, category, status FROM gov_general_requests
		WHERE chain_key = '' AND lower(btrim(category)) <> ALL($1)`, models.RequestExcludedCategories)
	if err != nil {
		return 0, err
	}
	type pend struct{ id, pin string }
	var todo []pend
	for rows.Next() {
		var id, cat, status string
		if err := rows.Scan(&id, &cat, &status); err != nil {
			rows.Close()
			return 0, err
		}
		base, owned := models.RequestChainForCategory(cat)
		if !owned {
			continue
		}
		flow, ferr := s.flowFor(ctx, base)
		if ferr != nil {
			rows.Close()
			return 0, ferr
		}
		switch models.RequestPosition(flow.Chain, status).Phase {
		case models.PhaseRequestor, models.PhaseDesk:
			todo = append(todo, pend{id, pins[base]})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var n int64
	for _, p := range todo {
		tag, err := s.pool.Exec(ctx, `UPDATE gov_general_requests SET chain_key = $2 WHERE id = $1::uuid AND chain_key = ''`, p.id, p.pin)
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}
