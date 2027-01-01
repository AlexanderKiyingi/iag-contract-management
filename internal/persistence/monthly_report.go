package persistence

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// Monthly-report persistence: contractors, per-(contract, period) progress
// reports, and contractor-level IPC valuations. Plain-column tables (no JSONB),
// so they follow the simple scan pattern used by obligations/budgets.

// ---------------- Contractors ----------------

const contractorCols = `id, name, contact, COALESCE(platform_user_id,'') AS platform_user_id, ` +
	`COALESCE(user_email,'') AS user_email, company, code, username, type, address, phone, ` +
	`email, payment_details, trade, status, notes, attachments, party_id, created_at, updated_at`

func (s *GovStore) ListContractors(ctx context.Context) ([]models.GovContractor, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+contractorCols+` FROM gov_contractors ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovContractor{}
	for rows.Next() {
		c, err := scanContractor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (s *GovStore) GetContractor(ctx context.Context, id string) (*models.GovContractor, error) {
	row := s.queryRow(ctx, `SELECT `+contractorCols+` FROM gov_contractors WHERE id=$1 OR name=$1`, id)
	c, err := scanContractor(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return c, err
}

// numberIfBlank calls insert with the number the client sent. When it sent none,
// insert gets the next one of the series (CTR-0001) inside a transaction that
// holds a lock until the row commits, so two people saving at the same moment
// cannot get the same number.
func (s *GovStore) numberIfBlank(ctx context.Context, sent, table, column, prefix string, insert func(q rowQuerier, number string) error) error {
	if sent = strings.TrimSpace(sent); sent != "" {
		return insert(s.pool, sent)
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "contract_management.number:"+table); err != nil {
			return err
		}
		var top int64
		// table and column are constants of the callers below, never input.
		err := tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(MAX(substring(%[1]s FROM $1)::bigint), 0) FROM %[2]s WHERE %[1]s LIKE $2`, column, table),
			"^"+prefix+"-([0-9]{1,12})$", prefix+"-%").Scan(&top)
		if err != nil {
			return err
		}
		return insert(tx, fmt.Sprintf("%s-%04d", prefix, top+1))
	})
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *GovStore) CreateContractor(ctx context.Context, c models.GovContractor) (*models.GovContractor, error) {
	var out *models.GovContractor
	err := s.numberIfBlank(ctx, c.Code, "gov_contractors", "code", "CTR", func(q rowQuerier, code string) (err error) {
		c.Code = code
		out, err = insertContractor(ctx, q, c)
		return err
	})
	return out, err
}

func insertContractor(ctx context.Context, q rowQuerier, c models.GovContractor) (*models.GovContractor, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO gov_contractors (
			id, name, contact, platform_user_id, user_email,
			company, code, username, type, address, phone, email,
			payment_details, trade, status, notes, attachments, party_id)
		VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),
			$6,$7,$8,$9,$10,$11,$12,$13,$14,COALESCE(NULLIF($15,''),'Active'),$16,$17,$18)
		RETURNING `+contractorCols,
		c.ID, c.Name, c.Contact, c.PlatformUserID, c.UserEmail,
		c.Company, c.Code, c.Username, c.Type, c.Address, c.Phone, c.Email,
		c.PaymentDetails, c.Trade, c.Status, c.Notes, c.Attachments, c.PartyID)
	return scanContractor(row)
}

// UpsertContractorByName inserts a contractor or returns the existing one with
// the same name. Used by the importer to dedupe the workbook's contractor names.
func (s *GovStore) UpsertContractorByName(ctx context.Context, c models.GovContractor) (*models.GovContractor, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_contractors (id, name, contact)
		VALUES ($1,$2,$3)
		ON CONFLICT (name) DO UPDATE SET
			contact = CASE WHEN EXCLUDED.contact <> '' THEN EXCLUDED.contact ELSE gov_contractors.contact END,
			updated_at = NOW()
		RETURNING `+contractorCols,
		c.ID, c.Name, c.Contact)
	return scanContractor(row)
}

func (s *GovStore) UpdateContractor(ctx context.Context, c models.GovContractor) (*models.GovContractor, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_contractors SET name=$2, contact=$3, platform_user_id=NULLIF($4,''),
			user_email=NULLIF($5,''), company=$6, code=$7, username=$8, type=$9,
			address=$10, phone=$11, email=$12, payment_details=$13, trade=$14,
			status=COALESCE(NULLIF($15,''),'Active'), notes=$16, attachments=$17,
			party_id=$18, updated_at=NOW()
		WHERE id=$1 RETURNING `+contractorCols,
		c.ID, c.Name, c.Contact, c.PlatformUserID, c.UserEmail,
		c.Company, c.Code, c.Username, c.Type, c.Address, c.Phone, c.Email,
		c.PaymentDetails, c.Trade, c.Status, c.Notes, c.Attachments, c.PartyID)
	cc, err := scanContractor(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return cc, err
}

// DeleteContractor removes a contractor only when nothing refers to it: no
// contract or valuation (foreign keys since 023), no payment certificate or
// project requisition naming it, and no platform sign-in linked to it.
// Anything else is refused with a message saying to set it inactive; finance
// AP also keeps contractor names as text, so a used contractor must stay.
func (s *GovStore) DeleteContractor(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var name, company, userID string
	err = tx.QueryRow(ctx, `SELECT name, COALESCE(company, ''), COALESCE(platform_user_id, '')
		FROM gov_contractors WHERE id=$1 FOR UPDATE`, id).Scan(&name, &company, &userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrGovNotFound
	}
	if err != nil {
		return err
	}
	var refs contractorRefs
	refs.SignIn = strings.TrimSpace(userID) != ""
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM gov_contracts  WHERE contractor_id = $1),
		       (SELECT count(*) FROM gov_valuations WHERE contractor_id = $1),
		       (SELECT count(*) FROM gov_payment_certificates
		         WHERE lower(btrim(contractor)) <> '' AND lower(btrim(contractor)) IN (lower(btrim($2)), lower(btrim($3)))),
		       (SELECT count(*) FROM gov_project_requisitions
		         WHERE lower(btrim(contractor)) <> '' AND lower(btrim(contractor)) IN (lower(btrim($2)), lower(btrim($3))))`,
		id, name, company).Scan(&refs.Contracts, &refs.Valuations, &refs.Certificates, &refs.Requisitions); err != nil {
		return err
	}
	if msg := refs.refusal(); msg != "" {
		return &models.RefusedError{Msg: msg}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gov_contractors WHERE id=$1`, id); err != nil {
		return refusedByReference(err)
	}
	return tx.Commit(ctx)
}

type contractorRefs struct {
	Contracts, Valuations, Certificates, Requisitions int
	SignIn                                            bool
}

func (c contractorRefs) refusal() string {
	var parts []string
	for _, k := range []struct {
		n         int
		one, many string
	}{
		{c.Contracts, "contract", "contracts"},
		{c.Valuations, "valuation", "valuations"},
		{c.Certificates, "payment certificate", "payment certificates"},
		{c.Requisitions, "project requisition", "project requisitions"},
	} {
		switch {
		case k.n == 1:
			parts = append(parts, "1 "+k.one)
		case k.n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", k.n, k.many))
		}
	}
	var what string
	switch {
	case len(parts) > 0 && c.SignIn:
		what = "has " + joinAnd(parts) + " and a platform sign-in"
	case c.SignIn:
		what = "has a platform sign-in"
	case len(parts) > 0:
		what = "has " + joinAnd(parts)
	default:
		return ""
	}
	return "This contractor " + what + "; set its status to inactive instead of deleting it"
}

func scanContractor(row pgx.Row) (*models.GovContractor, error) {
	var c models.GovContractor
	if err := row.Scan(
		&c.ID, &c.Name, &c.Contact, &c.PlatformUserID, &c.UserEmail,
		&c.Company, &c.Code, &c.Username, &c.Type, &c.Address, &c.Phone, &c.Email,
		&c.PaymentDetails, &c.Trade, &c.Status, &c.Notes, &c.Attachments,
		&c.PartyID, &c.CreatedAt, &c.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &c, nil
}

// ---------------- Project managers ----------------

const projectManagerCols = `id, name, COALESCE(email,'') AS email, created_at, updated_at`

func (s *GovStore) ListProjectManagers(ctx context.Context) ([]models.GovProjectManager, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectManagerCols+` FROM gov_project_managers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovProjectManager{}
	for rows.Next() {
		pm, err := scanProjectManager(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *pm)
	}
	return out, rows.Err()
}

// CreateProjectManager inserts a PM, or returns the existing one with the same
// name (case-insensitive dedupe) so the form's "add new" is idempotent.
func (s *GovStore) CreateProjectManager(ctx context.Context, pm models.GovProjectManager) (*models.GovProjectManager, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_project_managers (id, name, email)
		VALUES ($1,$2,NULLIF($3,''))
		ON CONFLICT (lower(name)) DO UPDATE SET
			email = CASE WHEN EXCLUDED.email IS NOT NULL AND EXCLUDED.email <> '' THEN EXCLUDED.email ELSE gov_project_managers.email END,
			updated_at = NOW()
		RETURNING `+projectManagerCols,
		pm.ID, pm.Name, pm.Email)
	return scanProjectManager(row)
}

// DeleteProjectManager removes a PM from the dropdown source. Contracts name
// their PM by text (gov_contracts.pm), not by id, so nothing references the
// row and nothing is orphaned by removing it.
func (s *GovStore) DeleteProjectManager(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gov_project_managers WHERE id=$1`, id)
	if err != nil {
		return refusedByReference(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrGovNotFound
	}
	return nil
}

func scanProjectManager(row pgx.Row) (*models.GovProjectManager, error) {
	var pm models.GovProjectManager
	if err := row.Scan(&pm.ID, &pm.Name, &pm.Email, &pm.CreatedAt, &pm.UpdatedAt); err != nil {
		return nil, err
	}
	return &pm, nil
}

// GetContractorForUser resolves the contractor a login is bound to, matching by
// platform user id (JWT subject) or email (case-insensitive). Either suffices.
func (s *GovStore) GetContractorForUser(ctx context.Context, userID, email string) (*models.GovContractor, error) {
	if userID == "" && email == "" {
		return nil, ErrGovNotFound
	}
	row := s.pool.QueryRow(ctx,
		`SELECT `+contractorCols+` FROM gov_contractors
		 WHERE (platform_user_id <> '' AND platform_user_id = $1)
		    OR (user_email <> '' AND lower(user_email) = lower($2))
		 LIMIT 1`, userID, email)
	c, err := scanContractor(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return c, err
}

// ---------------- Progress reports ----------------

const progressCols = `id, contract_id, period, progress, execution_status, current_activity,
	accomplishments, challenges, interventions, responsible, target_date, proposed_start,
	proposed_completion, duration, planned_next, planned_progress, created_at, updated_at`

func (s *GovStore) ListProgressReports(ctx context.Context, contractID string) ([]models.ProgressReport, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+progressCols+` FROM gov_progress_reports WHERE contract_id=$1 ORDER BY period DESC`, contractID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ProgressReport{}
	for rows.Next() {
		r, err := scanProgressReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ListProgressReportsByPeriod returns every contract's report for one period —
// the basis for the monthly rollup. An empty period returns every report,
// newest period first: the Contract Manager register lists the portfolio's
// reports with no period in hand, and the only alternative it had was one
// round trip per contract.
func (s *GovStore) ListProgressReportsByPeriod(ctx context.Context, period string) ([]models.ProgressReport, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if period == "" {
		rows, err = s.pool.Query(ctx, `SELECT `+progressCols+` FROM gov_progress_reports ORDER BY period DESC, contract_id`)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT `+progressCols+` FROM gov_progress_reports WHERE period=$1`, period)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ProgressReport{}
	for rows.Next() {
		r, err := scanProgressReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// UpsertProgressReport creates or replaces the report for a (contract, period).
func (s *GovStore) UpsertProgressReport(ctx context.Context, r models.ProgressReport) (*models.ProgressReport, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_progress_reports
			(id, contract_id, period, progress, execution_status, current_activity, accomplishments,
			 challenges, interventions, responsible, target_date, proposed_start, proposed_completion,
			 duration, planned_next, planned_progress)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (contract_id, period) DO UPDATE SET
			progress=EXCLUDED.progress, execution_status=EXCLUDED.execution_status,
			current_activity=EXCLUDED.current_activity, accomplishments=EXCLUDED.accomplishments,
			challenges=EXCLUDED.challenges, interventions=EXCLUDED.interventions,
			responsible=EXCLUDED.responsible, target_date=EXCLUDED.target_date,
			proposed_start=EXCLUDED.proposed_start, proposed_completion=EXCLUDED.proposed_completion,
			duration=EXCLUDED.duration, planned_next=EXCLUDED.planned_next,
			planned_progress=EXCLUDED.planned_progress, updated_at=NOW()
		RETURNING `+progressCols,
		r.ID, r.ContractID, r.Period, r.Progress, r.ExecutionStatus, r.CurrentActivity, r.Accomplishments,
		r.Challenges, r.Interventions, r.Responsible, r.TargetDate, r.ProposedStart, r.ProposedCompletion,
		r.Duration, r.PlannedNext, r.PlannedProgress)
	return scanProgressReport(row)
}

func (s *GovStore) DeleteProgressReport(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gov_progress_reports WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGovNotFound
	}
	return nil
}

func scanProgressReport(row pgx.Row) (*models.ProgressReport, error) {
	var r models.ProgressReport
	if err := row.Scan(&r.ID, &r.ContractID, &r.Period, &r.Progress, &r.ExecutionStatus, &r.CurrentActivity,
		&r.Accomplishments, &r.Challenges, &r.Interventions, &r.Responsible, &r.TargetDate, &r.ProposedStart,
		&r.ProposedCompletion, &r.Duration, &r.PlannedNext, &r.PlannedProgress, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

// ---------------- Valuations ----------------

const valuationCols = `id, contractor_id, contractor_name, period, contract_sum, amount_paid,
	verified_value_owed, consultant_recommendation, ceo_approval, remarks, verified_date,
	reference, due_date, currency, division, tax, status, attachments,
	created_at, updated_at`

func (s *GovStore) ListValuations(ctx context.Context, period string) ([]models.Valuation, error) {
	q := `SELECT ` + valuationCols + ` FROM gov_valuations`
	args := []any{}
	if period != "" {
		q += ` WHERE period=$1`
		args = append(args, period)
	}
	q += ` ORDER BY contractor_name`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.Valuation{}
	for rows.Next() {
		v, err := scanValuation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

func (s *GovStore) GetValuation(ctx context.Context, id string) (*models.Valuation, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+valuationCols+` FROM gov_valuations WHERE id=$1`, id)
	v, err := scanValuation(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return v, err
}

func (s *GovStore) CreateValuation(ctx context.Context, v models.Valuation) (*models.Valuation, error) {
	// The column defaults to 'Draft', but an explicit "" in the parameter list
	// overrides that default and writes an empty status. Callers that predate
	// the field (the monthly-report importer) send exactly that.
	if v.Status == "" {
		v.Status = models.ValuationDraft
	}
	var out *models.Valuation
	err := s.numberIfBlank(ctx, v.Reference, "gov_valuations", "reference", "PCERT", func(q rowQuerier, reference string) (err error) {
		v.Reference = reference
		out, err = insertValuation(ctx, q, v)
		return err
	})
	return out, err
}

func insertValuation(ctx context.Context, q rowQuerier, v models.Valuation) (*models.Valuation, error) {
	row := q.QueryRow(ctx, `
		INSERT INTO gov_valuations
			(id, contractor_id, contractor_name, period, contract_sum, amount_paid, verified_value_owed,
			 consultant_recommendation, ceo_approval, remarks, verified_date,
			 reference, due_date, currency, division, tax, status, attachments)
		VALUES ($1,NULLIF($2,''),$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		RETURNING `+valuationCols,
		v.ID, v.ContractorID, v.ContractorName, v.Period, v.ContractSum, v.AmountPaid, v.VerifiedValueOwed,
		v.ConsultantRecommendation, v.CEOApproval, v.Remarks, v.VerifiedDate,
		v.Reference, v.DueDate, v.Currency, v.Division, v.Tax, string(v.Status), v.Attachments)
	return scanValuation(row)
}

func (s *GovStore) UpdateValuation(ctx context.Context, v models.Valuation) (*models.Valuation, error) {
	if v.Status == "" {
		v.Status = models.ValuationDraft
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_valuations SET
			contractor_id=NULLIF($2,''), contractor_name=$3, period=$4, contract_sum=$5, amount_paid=$6,
			verified_value_owed=$7, consultant_recommendation=$8, ceo_approval=$9, remarks=$10,
			verified_date=$11, reference=$12, due_date=$13, currency=$14, division=$15, tax=$16,
			status=$17, attachments=$18, updated_at=NOW()
		WHERE id=$1 RETURNING `+valuationCols,
		v.ID, v.ContractorID, v.ContractorName, v.Period, v.ContractSum, v.AmountPaid, v.VerifiedValueOwed,
		v.ConsultantRecommendation, v.CEOApproval, v.Remarks, v.VerifiedDate,
		v.Reference, v.DueDate, v.Currency, v.Division, v.Tax, string(v.Status), v.Attachments)
	vv, err := scanValuation(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return vv, err
}

func (s *GovStore) DeleteValuation(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gov_valuations WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGovNotFound
	}
	return nil
}

func scanValuation(row pgx.Row) (*models.Valuation, error) {
	var v models.Valuation
	var contractorID *string
	var status string
	if err := row.Scan(&v.ID, &contractorID, &v.ContractorName, &v.Period, &v.ContractSum, &v.AmountPaid,
		&v.VerifiedValueOwed, &v.ConsultantRecommendation, &v.CEOApproval, &v.Remarks, &v.VerifiedDate,
		&v.Reference, &v.DueDate, &v.Currency, &v.Division, &v.Tax, &status, &v.Attachments,
		&v.CreatedAt, &v.UpdatedAt); err != nil {
		return nil, err
	}
	if contractorID != nil {
		v.ContractorID = *contractorID
	}
	v.Status = models.ValuationStatus(status)
	// Derived, never stored: computed here so every read path — list, get, and
	// the RETURNING clause of a write — reports the same balance.
	v.BalanceDue = v.Balance()
	return &v, nil
}

// ---------------- Challenges ----------------

const challengeCols = `id, contract_id, period, seq, category, description, affected, priority, action, owner,
	created_at, updated_at`

// ListChallenges returns the challenges register, optionally filtered to a
// single period and/or a single contract, ordered by sequence.
func (s *GovStore) ListChallenges(ctx context.Context, period, contractID string) ([]models.Challenge, error) {
	q := `SELECT ` + challengeCols + ` FROM gov_challenges`
	args := []any{}
	where := []string{}
	if period != "" {
		args = append(args, period)
		where = append(where, fmt.Sprintf("period=$%d", len(args)))
	}
	if contractID != "" {
		args = append(args, contractID)
		where = append(where, fmt.Sprintf("contract_id=$%d", len(args)))
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	q += ` ORDER BY period, seq`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.Challenge{}
	for rows.Next() {
		c, err := scanChallenge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (s *GovStore) GetChallenge(ctx context.Context, id string) (*models.Challenge, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+challengeCols+` FROM gov_challenges WHERE id=$1`, id)
	c, err := scanChallenge(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return c, err
}

// CreateChallenge appends a challenge to a period, assigning the next sequence
// number for that period so (period, seq) stays unique.
func (s *GovStore) CreateChallenge(ctx context.Context, c models.Challenge) (*models.Challenge, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_challenges (id, period, seq, category, description, affected, priority, action, owner, contract_id)
		VALUES ($1,$2,(SELECT COALESCE(MAX(seq),0)+1 FROM gov_challenges WHERE period=$2),$3,$4,$5,$6,$7,$8,$9)
		RETURNING `+challengeCols,
		c.ID, c.Period, c.Category, c.Description, c.Affected, c.Priority, c.Action, c.Owner, c.ContractID)
	return scanChallenge(row)
}

func (s *GovStore) UpdateChallenge(ctx context.Context, c models.Challenge) (*models.Challenge, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_challenges SET
			category=$2, description=$3, affected=$4, priority=$5, action=$6, owner=$7, contract_id=$8, updated_at=NOW()
		WHERE id=$1 RETURNING `+challengeCols,
		c.ID, c.Category, c.Description, c.Affected, c.Priority, c.Action, c.Owner, c.ContractID)
	cc, err := scanChallenge(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return cc, err
}

func (s *GovStore) DeleteChallenge(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gov_challenges WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGovNotFound
	}
	return nil
}

func scanChallenge(row pgx.Row) (*models.Challenge, error) {
	var c models.Challenge
	if err := row.Scan(&c.ID, &c.ContractID, &c.Period, &c.Seq, &c.Category, &c.Description, &c.Affected,
		&c.Priority, &c.Action, &c.Owner, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	return &c, nil
}

// ---------------- Action items ----------------

const actionItemCols = `id, period, seq, priority, text, party, target, status, created_at, updated_at`

// ListActionItems returns the action-item tracker, optionally filtered to a
// single period, ordered by sequence.
func (s *GovStore) ListActionItems(ctx context.Context, period string) ([]models.ActionItem, error) {
	q := `SELECT ` + actionItemCols + ` FROM gov_action_items`
	args := []any{}
	if period != "" {
		q += ` WHERE period=$1`
		args = append(args, period)
	}
	q += ` ORDER BY period, seq`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ActionItem{}
	for rows.Next() {
		a, err := scanActionItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *GovStore) GetActionItem(ctx context.Context, id string) (*models.ActionItem, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+actionItemCols+` FROM gov_action_items WHERE id=$1`, id)
	a, err := scanActionItem(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return a, err
}

// CreateActionItem appends an action item to a period, assigning the next
// sequence number for that period so (period, seq) stays unique.
func (s *GovStore) CreateActionItem(ctx context.Context, a models.ActionItem) (*models.ActionItem, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_action_items (id, period, seq, priority, text, party, target, status)
		VALUES ($1,$2,(SELECT COALESCE(MAX(seq),0)+1 FROM gov_action_items WHERE period=$2),$3,$4,$5,$6,$7)
		RETURNING `+actionItemCols,
		a.ID, a.Period, a.Priority, a.Text, a.Party, a.Target, a.Status)
	return scanActionItem(row)
}

// UpdateActionItem saves an action item. Moving it to another period gives it
// the next number there, since (period, seq) is unique.
func (s *GovStore) UpdateActionItem(ctx context.Context, a models.ActionItem) (*models.ActionItem, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_action_items SET
			priority=$2, text=$3, party=$4, target=$5, status=$6, period=$7,
			seq=CASE WHEN period=$7 THEN seq
			         ELSE (SELECT COALESCE(MAX(x.seq),0)+1 FROM gov_action_items x WHERE x.period=$7) END,
			updated_at=NOW()
		WHERE id=$1 RETURNING `+actionItemCols,
		a.ID, a.Priority, a.Text, a.Party, a.Target, a.Status, a.Period)
	aa, err := scanActionItem(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return aa, err
}

func (s *GovStore) DeleteActionItem(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gov_action_items WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGovNotFound
	}
	return nil
}

func scanActionItem(row pgx.Row) (*models.ActionItem, error) {
	var a models.ActionItem
	if err := row.Scan(&a.ID, &a.Period, &a.Seq, &a.Priority, &a.Text, &a.Party,
		&a.Target, &a.Status, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	return &a, nil
}
