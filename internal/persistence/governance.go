package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

// NextContractNumber returns the next auto-generated governance contract number
// of the form CT-<year>-NNNN, based on the highest existing numeric suffix among
// contracts already using that year's prefix. The number column is UNIQUE, so a
// rare concurrent collision just fails the insert (the caller can retry).
func (s *GovStore) NextContractNumber(ctx context.Context) (string, error) {
	prefix := fmt.Sprintf("CT-%d-", time.Now().UTC().Year())
	var maxN int
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(CAST(substring(number from '[0-9]+$') AS INTEGER)), 0)
		FROM gov_contracts WHERE number LIKE $1`, prefix+"%").Scan(&maxN)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%04d", prefix, maxN+1), nil
}

// NextRequisitionNo returns the next auto-generated requisition number of the
// form REQ-<year>-NNNN.
func (s *GovStore) NextRequisitionNo(ctx context.Context) (string, error) {
	prefix := fmt.Sprintf("REQ-%d-", time.Now().UTC().Year())
	var maxN int
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(CAST(substring(no from '[0-9]+$') AS INTEGER)), 0)
		FROM gov_requisitions WHERE no LIKE $1`, prefix+"%").Scan(&maxN)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s%04d", prefix, maxN+1), nil
}

var errNoTx = errors.New("retention release needs a transaction")

// ErrGovNotFound is returned when a governance contract/milestone is absent.
var ErrGovNotFound = errors.New("not found")

// ErrGovStale is returned when a signature or edit lands on a record that moved
// after the caller read it — two people signing one stage at the same moment.
// Nothing is written; the caller gets a 409.
var ErrGovStale error = &models.RefusedError{Msg: "this has already moved on: someone else acted on it at the same time. Refresh and look again"}

// ErrGovInUse is returned when a delete is refused because other rows still
// point at the one being removed — a contractor with contracts or valuations
// (migration 023's RESTRICT foreign keys). It is the caller's row that is in
// the way, not the service, so it maps to 409 rather than 500.
var ErrGovInUse = errors.New("still referenced by other records")

// refusedByReference turns Postgres's foreign-key violation (23503) into
// ErrGovInUse and leaves every other error as it is.
func refusedByReference(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrGovInUse
	}
	return err
}

// GovStore persists the contract-governance domain (gov_contracts,
// gov_milestones). Nested value objects are stored as JSONB so the rich UI
// shape round-trips without a table per sub-collection.
type GovStore struct {
	pool *pgxpool.Pool
	// chains is the platform chain store, when APPROVAL_CHAINS_FROM_DB is on.
	chains govChainStore
}

func NewGovStore(pool *pgxpool.Pool) *GovStore { return &GovStore{pool: pool} }

func jsonb(v any) ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}
	return json.Marshal(v)
}

// ----- Contracts -----

// govContractCols is the canonical gov_contracts column list, shared by the
// list/get SELECTs and the create/update RETURNING clauses so the column order
// stays in lockstep with scanGovContract.
const govContractCols = `id, number, name, contractor, contractor_id, contractor_contact, type,
	start_date, end_date, location, pm, department, value, retention, status,
	execution_status, progress, received, variation_total, planned_completion,
	documents, activity, created_at, updated_at, pm_project_id, conversation_id,
	COALESCE(currency,'') AS currency, other_values, exchange_rate::float8,
	manager_employee_no, manager_email`

func (s *GovStore) ListContracts(ctx context.Context) ([]models.GovContract, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+govContractCols+` FROM gov_contracts ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovContract{}
	for rows.Next() {
		c, err := scanGovContract(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// GetContract resolves by id or contract number and loads its milestones.
func (s *GovStore) GetContract(ctx context.Context, idOrNumber string) (*models.GovContract, error) {
	row := s.queryRow(ctx, `SELECT `+govContractCols+` FROM gov_contracts WHERE id = $1 OR number = $1`, idOrNumber)
	c, err := scanGovContract(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrGovNotFound
		}
		return nil, err
	}
	ms, err := s.ListMilestones(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	c.Milestones = ms
	return c, nil
}

func (s *GovStore) CreateContract(ctx context.Context, c models.GovContract) (*models.GovContract, error) {
	docs, _ := jsonb(c.Documents)
	act, _ := jsonb(c.Activity)
	exec := string(c.ExecutionStatus)
	if exec == "" {
		exec = string(models.ExecNotStarted)
	}
	row := s.queryRow(ctx, `
		INSERT INTO gov_contracts
			(id, number, name, contractor, contractor_id, contractor_contact, type, start_date, end_date,
			 location, pm, department, value, retention, status, execution_status, progress, received,
			 variation_total, planned_completion, documents, activity, pm_project_id, conversation_id, currency, exchange_rate,
			 manager_employee_no, manager_email)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,NULLIF($8,''),NULLIF($9,''),$10,$11,$12,$13,$14,$15,$16,$17,$18,
		        $19,NULLIF($20,''),$21::jsonb,$22::jsonb,$23,$24,COALESCE(NULLIF($25,''),'UGX'),$26,$27,$28)
		RETURNING `+govContractCols,
		c.ID, c.Number, c.Name, c.Contractor, c.ContractorID, c.ContractorContact, c.Type, c.StartDate, c.EndDate,
		c.Location, c.PM, c.Department, c.Value, c.Retention, string(c.Status), exec, c.Progress, c.Received,
		c.VariationTotal, c.PlannedCompletion, docs, act, c.PMProjectID, c.ConversationID, c.Currency, c.ExchangeRate,
		c.ManagerEmployeeNo, c.ManagerEmail)
	return scanGovContract(row)
}

// UpdateContract writes the full contract row (the controller computes the
// merged value from a patch + transition check).
func (s *GovStore) UpdateContract(ctx context.Context, c models.GovContract) (*models.GovContract, error) {
	docs, _ := jsonb(c.Documents)
	act, _ := jsonb(c.Activity)
	exec := string(c.ExecutionStatus)
	if exec == "" {
		exec = string(models.ExecNotStarted)
	}
	row := s.queryRow(ctx, `
		UPDATE gov_contracts SET
			name=$2, contractor=$3, contractor_id=NULLIF($4,''), contractor_contact=$5, type=$6,
			start_date=NULLIF($7,''), end_date=NULLIF($8,''), location=$9, pm=$10, department=$11,
			value=$12, retention=$13, status=$14, execution_status=$15, progress=$16, received=$17,
			variation_total=$18, planned_completion=NULLIF($19,''), documents=$20::jsonb, activity=$21::jsonb,
			pm_project_id=$22, conversation_id=$23, currency=COALESCE(NULLIF($24,''),'UGX'),
			number=$25, exchange_rate=$26, manager_employee_no=$27, manager_email=$28, updated_at=NOW()
		WHERE id=$1
		RETURNING `+govContractCols,
		c.ID, c.Name, c.Contractor, c.ContractorID, c.ContractorContact, c.Type, c.StartDate, c.EndDate,
		c.Location, c.PM, c.Department, c.Value, c.Retention, string(c.Status), exec, c.Progress, c.Received,
		c.VariationTotal, c.PlannedCompletion, docs, act, c.PMProjectID, c.ConversationID, c.Currency, c.Number, c.ExchangeRate,
		c.ManagerEmployeeNo, c.ManagerEmail)
	cc, err := scanGovContract(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return cc, err
}

// ContractNumberTaken reports whether another contract already carries this
// number. `number` is UNIQUE in the table; asking first turns what would be a
// constraint error into a 409 the caller can act on.
func (s *GovStore) ContractNumberTaken(ctx context.Context, number, excludeID string) (bool, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM gov_contracts WHERE number=$1 AND id<>$2`, number, excludeID).Scan(&n)
	return n > 0, err
}

// SetContractConversationID records the chat thread id, but only if one is not
// already set (so a re-run never clobbers an existing thread).
func (s *GovStore) SetContractConversationID(ctx context.Context, id, convID string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE gov_contracts SET conversation_id=$2, updated_at=NOW() WHERE id=$1 AND conversation_id=''`,
		id, convID)
	return err
}

// DeleteContract removes a governance contract only while it is a Draft or
// Under Review and nothing has been paid, varied, reported or requisitioned
// against it. Its milestones, obligations and close-out cascade with it.
//
// Past that point the contract is shared: finance books payables from its
// payments, procurement imports its requisitions, CRM quotes and
// project-management projects link to it. Deleting it there left those
// pointing at nothing, so it is refused, and the contract is Terminated or
// Closed instead.
func (s *GovStore) DeleteContract(ctx context.Context, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var cid, number string
	var status models.GovStatus
	err = tx.QueryRow(ctx, `SELECT id, number, status FROM gov_contracts WHERE id = $1 OR number = $1 FOR UPDATE`, id).
		Scan(&cid, &number, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrGovNotFound
	}
	if err != nil {
		return err
	}
	if status != models.GovDraft && status != models.GovUnderReview {
		return &models.RefusedError{Msg: fmt.Sprintf(
			"contract %s is %s; only a Draft or Under Review contract can be deleted. Terminate or close it instead.", number, status)}
	}
	var payments, variations, reports, requisitions int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM gov_payments WHERE contract_id = $1),
		       (SELECT count(*) FROM gov_variations WHERE contract_id = $1),
		       (SELECT count(*) FROM gov_progress_reports WHERE contract_id = $1),
		       (SELECT count(*) FROM gov_requisitions WHERE linked_contract IN ($1, $2))`,
		cid, number).Scan(&payments, &variations, &reports, &requisitions); err != nil {
		return err
	}
	if n := payments + variations + reports + requisitions; n > 0 {
		return &models.RefusedError{Msg: fmt.Sprintf(
			"contract %s has %d payment(s), %d variation(s), %d progress report(s) and %d requisition(s) recorded; it cannot be deleted. Terminate it instead.",
			number, payments, variations, reports, requisitions)}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM gov_contracts WHERE id = $1`, cid); err != nil {
		return refusedByReference(err)
	}
	return tx.Commit(ctx)
}

// GovCounts holds the server-computed nav badge counts for the governance UI.
type GovCounts struct {
	Contracts    int `json:"contracts"`
	Requisitions int `json:"requisitions"` // pending approval
	Approvals    int `json:"approvals"`    // pending across payments + variations + requisitions
	Obligations  int `json:"obligations"`  // open (not Met/Waived)
	Milestones   int `json:"milestones"`   // total
	Payments     int `json:"payments"`     // in-flight (not Paid)
	Variations   int `json:"variations"`   // pending
}

// Counts computes all governance nav badge numbers in a single query round-trip.
// "Attention" counts (requisitions/payments/variations/obligations) reflect
// items still in flight; contracts/milestones are totals.
func (s *GovStore) Counts(ctx context.Context) (GovCounts, error) {
	var c GovCounts
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM gov_contracts),
			(SELECT COUNT(*) FROM gov_requisitions WHERE status = 'Pending Approval'),
			(SELECT COUNT(*) FROM gov_obligations WHERE status NOT IN ('Met','Waived')),
			(SELECT COUNT(*) FROM gov_milestones),
			(SELECT COUNT(*) FROM gov_payments WHERE `+paymentOpenWhere+`),
			(SELECT COUNT(*) FROM gov_variations WHERE status = 'Pending')`,
	).Scan(&c.Contracts, &c.Requisitions, &c.Obligations, &c.Milestones, &c.Payments, &c.Variations)
	if err != nil {
		return c, err
	}
	// Approvals badge = everything awaiting a human decision.
	c.Approvals = c.Requisitions + c.Payments + c.Variations
	return c, nil
}

// ----- Milestones -----

func (s *GovStore) ListMilestones(ctx context.Context, contractID string) ([]models.GovMilestone, error) {
	rows, err := s.query(ctx, `
		SELECT id, contract_id, name, value, target_date, status, scope, deliverables, checklist,
		       docs, comments, inspection, completion_report, sort_order, currency
		FROM gov_milestones WHERE contract_id = $1 ORDER BY sort_order, created_at`, contractID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovMilestone{}
	for rows.Next() {
		m, err := scanGovMilestone(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// ListAllMilestones returns every milestone across all contracts (each carries
// its contractId), so the portfolio Milestones page and nav counts need one
// round-trip instead of a per-contract fan-out.
func (s *GovStore) ListAllMilestones(ctx context.Context) ([]models.GovMilestone, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, contract_id, name, value, target_date, status, scope, deliverables, checklist,
		       docs, comments, inspection, completion_report, sort_order, currency
		FROM gov_milestones ORDER BY contract_id, sort_order, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovMilestone{}
	for rows.Next() {
		m, err := scanGovMilestone(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (s *GovStore) GetMilestone(ctx context.Context, id string) (*models.GovMilestone, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, contract_id, name, value, target_date, status, scope, deliverables, checklist,
		       docs, comments, inspection, completion_report, sort_order, currency
		FROM gov_milestones WHERE id = $1`, id)
	m, err := scanGovMilestone(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return m, err
}

func (s *GovStore) CreateMilestone(ctx context.Context, m models.GovMilestone) (*models.GovMilestone, error) {
	scope, _ := jsonb(m.Scope)
	deliv, _ := jsonb(m.Deliverables)
	chk, _ := jsonb(m.Checklist)
	docs, _ := jsonb(m.Docs)
	com, _ := jsonb(m.Comments)
	insp, _ := jsonb(m.Inspection)
	cr, _ := jsonb(m.CompletionReport)
	// Append to the end of the contract's milestone list.
	var nextOrder int
	_ = s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(sort_order)+1,0) FROM gov_milestones WHERE contract_id=$1`, m.ContractID).Scan(&nextOrder)
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_milestones
			(id, contract_id, name, value, target_date, status, scope, deliverables, checklist,
			 docs, comments, inspection, completion_report, sort_order, currency)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7::jsonb,$8::jsonb,$9::jsonb,$10::jsonb,$11::jsonb,$12::jsonb,$13::jsonb,$14,$15)
		RETURNING id, contract_id, name, value, target_date, status, scope, deliverables, checklist,
		          docs, comments, inspection, completion_report, sort_order, currency`,
		m.ID, m.ContractID, m.Name, m.Value, m.TargetDate, m.Status, scope, deliv, chk, docs, com, insp, cr, nextOrder, m.Currency)
	return scanGovMilestone(row)
}

func (s *GovStore) UpdateMilestone(ctx context.Context, m models.GovMilestone) (*models.GovMilestone, error) {
	scope, _ := jsonb(m.Scope)
	deliv, _ := jsonb(m.Deliverables)
	chk, _ := jsonb(m.Checklist)
	docs, _ := jsonb(m.Docs)
	com, _ := jsonb(m.Comments)
	insp, _ := jsonb(m.Inspection)
	cr, _ := jsonb(m.CompletionReport)
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_milestones SET
			contract_id=$13, name=$2, value=$3, target_date=NULLIF($4,''), status=$5, scope=$6::jsonb,
			deliverables=$7::jsonb, checklist=$8::jsonb, docs=$9::jsonb, comments=$10::jsonb,
			inspection=$11::jsonb, completion_report=$12::jsonb, currency=$14, updated_at=NOW()
		WHERE id=$1
		RETURNING id, contract_id, name, value, target_date, status, scope, deliverables, checklist,
		          docs, comments, inspection, completion_report, sort_order, currency`,
		m.ID, m.Name, m.Value, m.TargetDate, m.Status, scope, deliv, chk, docs, com, insp, cr, m.ContractID, m.Currency)
	mm, err := scanGovMilestone(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return mm, err
}

func (s *GovStore) DeleteMilestone(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gov_milestones WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrGovNotFound
	}
	return nil
}

// ----- scanners -----

func scanGovContract(row pgx.Row) (*models.GovContract, error) {
	var c models.GovContract
	var status, execStatus string
	var contractorID, startDate, endDate, plannedCompletion *string
	var docs, act, others []byte
	var created, updated time.Time
	if err := row.Scan(&c.ID, &c.Number, &c.Name, &c.Contractor, &contractorID, &c.ContractorContact, &c.Type,
		&startDate, &endDate, &c.Location, &c.PM, &c.Department, &c.Value, &c.Retention, &status,
		&execStatus, &c.Progress, &c.Received, &c.VariationTotal, &plannedCompletion,
		&docs, &act, &created, &updated, &c.PMProjectID, &c.ConversationID, &c.Currency, &others, &c.ExchangeRate,
		&c.ManagerEmployeeNo, &c.ManagerEmail); err != nil {
		return nil, err
	}
	c.OtherValues = map[string]int64{}
	_ = json.Unmarshal(others, &c.OtherValues)
	c.Status = models.GovStatus(status)
	c.ExecutionStatus = models.ExecutionStatus(execStatus)
	if contractorID != nil {
		c.ContractorID = *contractorID
	}
	if startDate != nil {
		c.StartDate = *startDate
	}
	if endDate != nil {
		c.EndDate = *endDate
	}
	if plannedCompletion != nil {
		c.PlannedCompletion = *plannedCompletion
	}
	c.Documents = []models.GovDoc{}
	c.Activity = []models.GovActivity{}
	_ = json.Unmarshal(docs, &c.Documents)
	_ = json.Unmarshal(act, &c.Activity)
	c.CreatedAt, c.UpdatedAt = created, updated
	return &c, nil
}

func scanGovMilestone(row pgx.Row) (*models.GovMilestone, error) {
	var m models.GovMilestone
	var targetDate *string
	var scope, deliv, chk, docs, com, insp, cr []byte
	if err := row.Scan(&m.ID, &m.ContractID, &m.Name, &m.Value, &targetDate, &m.Status,
		&scope, &deliv, &chk, &docs, &com, &insp, &cr, &m.SortOrder, &m.Currency); err != nil {
		return nil, err
	}
	if targetDate != nil {
		m.TargetDate = *targetDate
	}
	m.Scope = []models.ScopeItem{}
	m.Deliverables = []models.Deliverable{}
	m.Checklist = []models.ChecklistItem{}
	m.Docs = []models.GovDoc{}
	m.Comments = []models.GovComment{}
	_ = json.Unmarshal(scope, &m.Scope)
	_ = json.Unmarshal(deliv, &m.Deliverables)
	_ = json.Unmarshal(chk, &m.Checklist)
	_ = json.Unmarshal(docs, &m.Docs)
	_ = json.Unmarshal(com, &m.Comments)
	if len(insp) > 0 && string(insp) != "null" {
		_ = json.Unmarshal(insp, &m.Inspection)
	}
	if len(cr) > 0 && string(cr) != "null" {
		_ = json.Unmarshal(cr, &m.CompletionReport)
	}
	return &m, nil
}

// queryRow runs on the transaction carried on ctx (InTx), else on the pool.
func (s *GovStore) queryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if tx, ok := outbox.TxFrom(ctx); ok {
		return tx.QueryRow(ctx, sql, args...)
	}
	return s.pool.QueryRow(ctx, sql, args...)
}

// query and exec are queryRow's siblings. Work inside InTx must read on the
// transaction's own connection: while a row is locked, others wait on it with a
// connection each, and a holder that then needs a second one from a full pool
// would never get it.
func (s *GovStore) query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if tx, ok := outbox.TxFrom(ctx); ok {
		return tx.Query(ctx, sql, args...)
	}
	return s.pool.Query(ctx, sql, args...)
}

func (s *GovStore) exec(ctx context.Context, sql string, args ...any) error {
	if tx, ok := outbox.TxFrom(ctx); ok {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}
	_, err := s.pool.Exec(ctx, sql, args...)
	return err
}

// MoveMilestoneCurrency re-labels a contract's milestones priced in from
// (or in the main currency, "") as to, when its main currency changes. The
// amounts stay as entered: changing the currency corrects how the contract is
// denominated, it does not convert it. Runs on the transaction on ctx.
func (s *GovStore) MoveMilestoneCurrency(ctx context.Context, contractID, from, to string) error {
	sql := `UPDATE gov_milestones SET currency=$3, updated_at=NOW()
		WHERE contract_id=$1 AND (UPPER(currency)=$2 OR currency='')`
	if tx, ok := outbox.TxFrom(ctx); ok {
		_, err := tx.Exec(ctx, sql, contractID, from, to)
		return err
	}
	_, err := s.pool.Exec(ctx, sql, contractID, from, to)
	return err
}
