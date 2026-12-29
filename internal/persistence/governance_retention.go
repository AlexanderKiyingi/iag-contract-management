package persistence

import (
	"context"
	"time"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
	"github.com/alvor-technologies/iag-contract-management/internal/outbox"
)

// ListRetentionReleases returns every release on a contract, oldest first.
func (s *GovStore) ListRetentionReleases(ctx context.Context, contractID string) ([]models.GovRetentionRelease, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, contract_id, amount, currency, reason, released_by, created_at
		FROM gov_retention_releases WHERE contract_id = $1 ORDER BY created_at, id`, contractID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GovRetentionRelease{}
	for rows.Next() {
		var r models.GovRetentionRelease
		if err := rows.Scan(&r.ID, &r.ContractID, &r.Amount, &r.Currency, &r.Reason, &r.ReleasedBy, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReleaseRetention records a release inside the caller's InTx. It locks the
// contract row first, so two simultaneous releases cannot both pass the
// "no more than is held" check, then calls build with the retention held to
// get the release to store (or an error to refuse). The event that announces
// it is enqueued by the caller on the same transaction.
func (s *GovStore) ReleaseRetention(ctx context.Context, c models.GovContract,
	build func(held func(currency string) int64) (*models.GovRetentionRelease, error)) (*models.GovRetentionRelease, error) {
	tx, ok := outbox.TxFrom(ctx)
	if !ok {
		return nil, errNoTx
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM gov_contracts WHERE id=$1 FOR UPDATE`, c.ID); err != nil {
		return nil, err
	}
	pays, err := s.ListPayments(ctx, c.ID, "")
	if err != nil {
		return nil, err
	}
	rels, err := s.ListRetentionReleases(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	rel, err := build(func(cur string) int64 { return models.RetentionHeld(c, pays, rels, cur) })
	if err != nil || rel == nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO gov_retention_releases (id, contract_id, amount, currency, reason, released_by)
		VALUES ($1,$2,$3,$4,$5,$6)`,
		rel.ID, rel.ContractID, rel.Amount, rel.Currency, rel.Reason, rel.ReleasedBy)
	if err != nil {
		return nil, err
	}
	return rel, nil
}

// PaymentPosition reads where a contract's payments stand.
func (s *GovStore) PaymentPosition(ctx context.Context, c models.GovContract, asOf time.Time) (models.PaymentPosition, error) {
	ms, err := s.ListMilestones(ctx, c.ID)
	if err != nil {
		return models.PaymentPosition{}, err
	}
	payments, err := s.ListPayments(ctx, c.ID, "")
	if err != nil {
		return models.PaymentPosition{}, err
	}
	releases, err := s.ListRetentionReleases(ctx, c.ID)
	if err != nil {
		return models.PaymentPosition{}, err
	}
	return models.NewPaymentPosition(c, ms, payments, releases, asOf), nil
}
