package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

// ----- Payments -----

func (s *GovStore) CreatePayment(ctx context.Context, p models.GovPayment) (*models.GovPayment, error) {
	hist, _ := jsonb(p.History)
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_payments (id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, chain_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11)
		RETURNING id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at`,
		p.ID, p.MilestoneID, p.ContractID, p.Amount, p.Retention, p.Payable, p.Stage, p.Status, hist, p.Currency, p.ChainKey)
	return s.scanPaymentPinned(ctx, row)
}

func (s *GovStore) GetPayment(ctx context.Context, id string) (*models.GovPayment, error) {
	s.RefreshChains(ctx)
	row := s.pool.QueryRow(ctx, `
		SELECT id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at
		FROM gov_payments WHERE id = $1`, id)
	p, err := s.scanPaymentPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return p, err
}

func (s *GovStore) GetPaymentByMilestone(ctx context.Context, milestoneID string) (*models.GovPayment, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at
		FROM gov_payments WHERE milestone_id = $1`, milestoneID)
	p, err := s.scanPaymentPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return p, err
}

func (s *GovStore) UpdatePayment(ctx context.Context, p models.GovPayment) (*models.GovPayment, error) {
	hist, _ := jsonb(p.History)
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_payments SET stage=$2, status=$3, history=$4::jsonb, updated_at=NOW()
		WHERE id=$1
		RETURNING id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at`,
		p.ID, p.Stage, p.Status, hist)
	pp, err := s.scanPaymentPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return pp, err
}

// UpdatePaymentAmounts writes the money columns only.
//
// UpdatePayment above is the chain writer (stage, status, history). Correcting
// a payment's figures before anyone has approved it is a different act and gets
// its own statement, so a correction can never disturb the chain.
func (s *GovStore) UpdatePaymentAmounts(ctx context.Context, p models.GovPayment) (*models.GovPayment, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_payments SET amount=$2, retention=$3, payable=$4, updated_at=NOW()
		WHERE id=$1
		RETURNING id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at`,
		p.ID, p.Amount, p.Retention, p.Payable)
	pp, err := s.scanPaymentPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return pp, err
}

// ListPayments returns the payment queue across all milestones, newest first,
// with optional contract and status filters (the basis for the finance payment
// dashboard). An empty filter matches everything.
func (s *GovStore) ListPayments(ctx context.Context, contractID, status string) ([]models.GovPayment, error) {
	q := `SELECT id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at
		FROM gov_payments`
	args := []any{}
	conds := []string{}
	if contractID != "" {
		args = append(args, contractID)
		conds = append(conds, "contract_id = $"+strconv.Itoa(len(args)))
	}
	if status != "" {
		args = append(args, status)
		conds = append(conds, "status = $"+strconv.Itoa(len(args)))
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC"
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovPayment{}
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return s.pinPayments(ctx, out, rows.Err())
}

func scanPayment(row pgx.Row) (*models.GovPayment, error) {
	var p models.GovPayment
	var hist []byte
	if err := row.Scan(&p.ID, &p.MilestoneID, &p.ContractID, &p.Amount, &p.Retention, &p.Payable,
		&p.Stage, &p.Status, &hist, &p.Currency, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	p.History = []models.PaymentStep{}
	_ = json.Unmarshal(hist, &p.History)
	return &p, nil
}

// ----- Variations -----

func (s *GovStore) CreateVariation(ctx context.Context, v models.GovVariation) (*models.GovVariation, error) {
	app, _ := jsonb(v.Approvals)
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_variations
			(id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate, chain_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15)
		RETURNING id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate::float8, created_at, updated_at`,
		v.ID, v.ContractID, v.Number, v.Title, v.Amount, v.ExtensionDays, v.Description, v.Reason, v.Impact, v.Status, v.Stage, app, v.Currency, v.ExchangeRate, v.ChainKey)
	return s.scanVariationPinned(ctx, row)
}

func (s *GovStore) GetVariation(ctx context.Context, id string) (*models.GovVariation, error) {
	s.RefreshChains(ctx)
	row := s.pool.QueryRow(ctx, `
		SELECT id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate::float8, created_at, updated_at
		FROM gov_variations WHERE id = $1`, id)
	v, err := s.scanVariationPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return v, err
}

func (s *GovStore) ListVariations(ctx context.Context, contractID string) ([]models.GovVariation, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate::float8, created_at, updated_at
		FROM gov_variations WHERE contract_id = $1 ORDER BY created_at`, contractID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovVariation{}
	for rows.Next() {
		v, err := scanVariation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return s.pinVariations(ctx, out, rows.Err())
}

// ListAllVariations returns variations across all contracts, newest first, with
// optional contract and status filters (the basis for the variations approval
// queue). An empty filter matches everything.
func (s *GovStore) ListAllVariations(ctx context.Context, contractID, status string) ([]models.GovVariation, error) {
	q := `SELECT id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate::float8, created_at, updated_at
		FROM gov_variations`
	args := []any{}
	conds := []string{}
	if contractID != "" {
		args = append(args, contractID)
		conds = append(conds, "contract_id = $"+strconv.Itoa(len(args)))
	}
	if status != "" {
		args = append(args, status)
		conds = append(conds, "status = $"+strconv.Itoa(len(args)))
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC"
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovVariation{}
	for rows.Next() {
		v, err := scanVariation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return s.pinVariations(ctx, out, rows.Err())
}

func (s *GovStore) UpdateVariation(ctx context.Context, v models.GovVariation) (*models.GovVariation, error) {
	app, _ := jsonb(v.Approvals)
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_variations SET status=$2, stage=$3, approvals=$4::jsonb, updated_at=NOW()
		WHERE id=$1
		RETURNING id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate::float8, created_at, updated_at`,
		v.ID, v.Status, v.Stage, app)
	vv, err := s.scanVariationPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return vv, err
}

// UpdateVariationDetails writes the descriptive columns only.
//
// UpdateVariation above is the chain writer — it touches status, stage and
// approvals and nothing else. Correcting a typo in a variation's title must not
// go anywhere near those, so it gets its own statement rather than a flag on
// that one.
func (s *GovStore) UpdateVariationDetails(ctx context.Context, v models.GovVariation) (*models.GovVariation, error) {
	row := s.pool.QueryRow(ctx, `
		UPDATE gov_variations SET number=$2, title=$3, amount=$4, extension_days=$5,
			description=$6, reason=$7, impact=$8, currency=$9, exchange_rate=$10, updated_at=NOW()
		WHERE id=$1
		RETURNING id, contract_id, number, title, amount, extension_days, description, reason, impact, status, stage, approvals, currency, exchange_rate::float8, created_at, updated_at`,
		v.ID, v.Number, v.Title, v.Amount, v.ExtensionDays, v.Description, v.Reason, v.Impact, v.Currency, v.ExchangeRate)
	vv, err := s.scanVariationPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return vv, err
}

// AddContractValue applies a variation's value impact to the contract total.
func (s *GovStore) AddContractValue(ctx context.Context, contractID string, delta int64) error {
	_, err := s.pool.Exec(ctx, `UPDATE gov_contracts SET value = value + $2, updated_at = NOW() WHERE id = $1`, contractID, delta)
	return err
}

// AddContractOtherValue applies an approved variation priced in a currency
// other than the contract's main one: it adds to that currency's entry in
// other_values, creating it on first use.
func (s *GovStore) AddContractOtherValue(ctx context.Context, contractID, currency string, delta int64) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE gov_contracts
		   SET other_values = jsonb_set(COALESCE(other_values, '{}'::jsonb), ARRAY[$2::text],
		           to_jsonb(COALESCE((other_values->>$2)::bigint, 0) + $3::bigint)),
		       updated_at = NOW()
		 WHERE id = $1`, contractID, currency, delta)
	return err
}

// ExtendContractEnd moves a contract's end date out by a variation's time
// extension and returns the new date. A contract with no YYYY-MM-DD end date
// (none set, or free text from an old import) is left alone and "" comes back:
// there is no date to extend, and guessing one would be worse than not moving.
func (s *GovStore) ExtendContractEnd(ctx context.Context, contractID string, days int) (string, error) {
	if days == 0 {
		return "", nil
	}
	var end string
	err := s.pool.QueryRow(ctx, `
		UPDATE gov_contracts
		   SET end_date = to_char(left(end_date, 10)::date + $2::int, 'YYYY-MM-DD'), updated_at = NOW()
		 WHERE id = $1 AND end_date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}'
		RETURNING end_date`, contractID, days).Scan(&end)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return end, err
}

func scanVariation(row pgx.Row) (*models.GovVariation, error) {
	var v models.GovVariation
	var app []byte
	if err := row.Scan(&v.ID, &v.ContractID, &v.Number, &v.Title, &v.Amount, &v.ExtensionDays,
		&v.Description, &v.Reason, &v.Impact, &v.Status, &v.Stage, &app, &v.Currency, &v.ExchangeRate, &v.CreatedAt, &v.UpdatedAt); err != nil {
		return nil, err
	}
	v.Approvals = []models.VariationApproval{}
	_ = json.Unmarshal(app, &v.Approvals)
	return &v, nil
}

// InTx runs fn inside a single transaction and attaches that transaction to the
// context it passes on, so an outbox Enqueue made inside fn commits with the
// domain write instead of after it.
//
// The governance payment workflow needs this: its authorization stage is what
// tells finance to book a payable. Advancing the stage and recording that
// instruction have to be one atomic act, or a request that commits and then
// fails to enqueue leaves a payment authorized in contracts and invisible to
// finance, with nothing to reconcile from.
func (s *GovStore) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := fn(outbox.WithTx(ctx, tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// UpdatePaymentTx is UpdatePayment against the transaction carried on ctx.
func (s *GovStore) UpdatePaymentTx(ctx context.Context, p models.GovPayment) (*models.GovPayment, error) {
	tx, ok := outbox.TxFrom(ctx)
	if !ok {
		return s.UpdatePayment(ctx, p)
	}
	hist, _ := jsonb(p.History)
	row := tx.QueryRow(ctx, `
		UPDATE gov_payments SET stage=$2, status=$3, history=$4::jsonb, updated_at=NOW()
		WHERE id=$1
		RETURNING id, milestone_id, contract_id, amount, retention, payable, stage, status, history, currency, created_at, updated_at`,
		p.ID, p.Stage, p.Status, hist)
	pp, err := s.scanPaymentPinned(ctx, row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrGovNotFound
	}
	return pp, err
}
