package persistence

import (
	"context"
	"strings"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// UpsertSupplierParty mirrors one supplier from party.vendor.upserted
// (migration 027). Empty fields never blank ones already known.
func (s *GovStore) UpsertSupplierParty(ctx context.Context, p models.SupplierParty) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO gov_supplier_parties (party_id, code, name, email, phone, currency, status, source, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NOW())
		ON CONFLICT (party_id) DO UPDATE SET
		    code     = COALESCE(NULLIF(EXCLUDED.code, ''), gov_supplier_parties.code),
		    name     = COALESCE(NULLIF(EXCLUDED.name, ''), gov_supplier_parties.name),
		    email    = COALESCE(NULLIF(EXCLUDED.email, ''), gov_supplier_parties.email),
		    phone    = COALESCE(NULLIF(EXCLUDED.phone, ''), gov_supplier_parties.phone),
		    currency = COALESCE(NULLIF(EXCLUDED.currency, ''), gov_supplier_parties.currency),
		    status   = COALESCE(NULLIF(EXCLUDED.status, ''), gov_supplier_parties.status),
		    source   = COALESCE(NULLIF(EXCLUDED.source, ''), gov_supplier_parties.source),
		    updated_at = NOW()`,
		strings.TrimSpace(p.PartyID), strings.TrimSpace(p.Code), strings.TrimSpace(p.Name),
		strings.TrimSpace(p.Email), strings.TrimSpace(p.Phone), strings.TrimSpace(p.Currency),
		strings.TrimSpace(p.Status), strings.TrimSpace(p.Source))
	return err
}

// ListSupplierParties returns mirrored suppliers by name, optionally those
// whose name or code contains q.
func (s *GovStore) ListSupplierParties(ctx context.Context, q string) ([]models.SupplierParty, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT party_id, code, name, email, phone, currency, status, source, updated_at
		FROM gov_supplier_parties
		WHERE $1 = '' OR name ILIKE '%' || $1 || '%' OR code ILIKE '%' || $1 || '%'
		ORDER BY name LIMIT 500`, strings.TrimSpace(q))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.SupplierParty{}
	for rows.Next() {
		var p models.SupplierParty
		if err := rows.Scan(&p.PartyID, &p.Code, &p.Name, &p.Email, &p.Phone, &p.Currency, &p.Status, &p.Source, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
