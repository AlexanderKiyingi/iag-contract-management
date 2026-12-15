package persistence

import (
	"context"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// clientErrorKeepDays bounds the log: rows older than this are dropped as new
// ones arrive, so a failure loop cannot grow the table without limit.
const clientErrorKeepDays = 90

// RecordClientError appends one desk failure and trims rows past retention.
func (s *GovStore) RecordClientError(ctx context.Context, e models.ClientError) (*models.ClientError, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO gov_client_errors (user_name, area, action, message, page, status, contract_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING id, logged_at`,
		e.User, e.Area, e.Action, e.Message, e.Page, e.Status, e.ContractID)
	if err := row.Scan(&e.ID, &e.LoggedAt); err != nil {
		return nil, err
	}
	if e.ID%50 == 0 {
		_, _ = s.pool.Exec(ctx, `DELETE FROM gov_client_errors WHERE logged_at < NOW() - make_interval(days => $1)`, clientErrorKeepDays)
	}
	return &e, nil
}

// ListClientErrors returns the newest failures first, at most limit rows.
func (s *GovStore) ListClientErrors(ctx context.Context, limit int) ([]models.ClientError, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, logged_at, user_name, area, action, message, page, status, contract_id
		  FROM gov_client_errors ORDER BY logged_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.ClientError{}
	for rows.Next() {
		var e models.ClientError
		if err := rows.Scan(&e.ID, &e.LoggedAt, &e.User, &e.Area, &e.Action, &e.Message, &e.Page, &e.Status, &e.ContractID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
