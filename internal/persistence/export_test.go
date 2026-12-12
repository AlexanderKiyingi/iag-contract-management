package persistence

import "github.com/jackc/pgx/v5/pgxpool"

// Pool exposes the store's pool to the external test package.
func (s *GovStore) Pool() *pgxpool.Pool { return s.pool }
