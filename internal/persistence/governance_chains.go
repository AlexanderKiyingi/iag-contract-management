package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// The governance approval desk matrix (migration 026). Tables are always
// addressed schema-qualified: the database is shared, and an unqualified name
// could resolve to another service's table in public.

// ErrGovChainInFlight refuses a structural edit to a chain while documents are
// still walking it.
var ErrGovChainInFlight = errors.New("approval chain has documents in flight")

// inFlightQuery counts the documents of a chain that are still being approved.
// A document sits on a desk by index, so changing the desk sequence under it
// would move it to a different stage or past the end.
var inFlightQuery = map[string]string{
	models.ChainGovPayment:     `SELECT COUNT(*) FROM gov_payments WHERE ` + inFlightWhere[models.ChainGovPayment],
	models.ChainGovVariation:   `SELECT COUNT(*) FROM gov_variations WHERE ` + inFlightWhere[models.ChainGovVariation],
	models.ChainGovRequisition: `SELECT COUNT(*) FROM gov_requisitions WHERE ` + inFlightWhere[models.ChainGovRequisition],
}

// paymentOpenWhere: a payment still has a desk to clear. Its status names the
// desk it waits at, and the last desk is called "Paid" like the finished state,
// so the status alone reads a payment waiting to be marked paid as done.
const paymentOpenWhere = `(status <> 'Paid' OR stage < jsonb_array_length(history))`

// inFlightWhere is what "still being approved" means for each chain's table.
var inFlightWhere = map[string]string{
	models.ChainGovPayment:     paymentOpenWhere,
	models.ChainGovVariation:   `status = 'Pending'`,
	models.ChainGovRequisition: `status = 'Pending Approval'`,
}

// ListApprovalChains reads the matrix as stored, chains in display order.
// Chains with no desk rows are omitted.
func (g *GovStore) ListApprovalChains(ctx context.Context) ([]models.GovApprovalChain, error) {
	rows, err := g.pool.Query(ctx, `
		SELECT c.chain_key, c.label, c.terminal_label, c.no_successive_approver,
		       d.desk, d.label, d.role_patterns, d.required_perm, d.min_value, d.allow_requester
		FROM contracts.gov_approval_chains c
		JOIN contracts.gov_approval_desks d ON d.chain_key = c.chain_key
		ORDER BY c.chain_key, d.position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byKey := map[string]*models.GovApprovalChain{}
	for rows.Next() {
		var (
			c models.GovApprovalChain
			d models.GovApprovalDesk
		)
		if err := rows.Scan(&c.ChainKey, &c.Label, &c.TerminalLabel, &c.NoSuccessiveApprover,
			&d.Desk, &d.Label, &d.RolePatterns, &d.RequiredPerm, &d.MinValue, &d.AllowRequester); err != nil {
			return nil, err
		}
		cur, ok := byKey[c.ChainKey]
		if !ok {
			cc := c
			cur = &cc
			byKey[c.ChainKey] = cur
		}
		cur.Desks = append(cur.Desks, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]models.GovApprovalChain, 0, len(byKey))
	for _, key := range models.GovernanceChainKeys {
		if c, ok := byKey[key]; ok {
			out = append(out, *c)
			delete(byKey, key)
		}
	}
	for _, c := range byKey { // unrouted chains, if someone inserted one by hand
		out = append(out, *c)
	}
	return out, nil
}

// GetApprovalChain reads one stored chain.
func (g *GovStore) GetApprovalChain(ctx context.Context, key string) (*models.GovApprovalChain, error) {
	all, err := g.ListApprovalChains(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range all {
		if c.ChainKey == key {
			return &c, nil
		}
	}
	return nil, ErrGovNotFound
}

// LoadApprovalChains reads the matrix and installs it as the live engine. On
// any error — unreadable tables, a missing chain, a definition that does not
// compile — the running matrix is left as it was.
func (g *GovStore) LoadApprovalChains(ctx context.Context) error {
	chains, err := g.ListApprovalChains(ctx)
	if err != nil {
		return fmt.Errorf("read approval chains: %w", err)
	}
	routed := chains[:0:0]
	for _, c := range chains {
		if slices.Contains(models.GovernanceChainKeys, c.ChainKey) {
			routed = append(routed, c)
		}
	}
	if len(routed) == 0 {
		return fmt.Errorf("%w: contracts.gov_approval_desks is empty", models.ErrGovChainInvalid)
	}
	return models.InstallGovernanceChains(routed)
}

// ApprovalChainInFlight counts the documents still walking a chain.
func (g *GovStore) ApprovalChainInFlight(ctx context.Context, key string) (int, error) {
	return chainInFlight(ctx, g.pool.QueryRow, key)
}

func chainInFlight(ctx context.Context, q func(context.Context, string, ...any) pgx.Row, key string) (int, error) {
	sql, ok := inFlightQuery[key]
	if !ok {
		return 0, ErrGovNotFound
	}
	var n int
	if err := q(ctx, sql).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// ReplaceApprovalChain rewrites one chain's desks and reloads the engine.
//
// The whole chain is replaced, as procurement's matrix does, because a chain is
// only meaningful as an ordered whole. The definition is validated by
// compiling it into an engine registry before anything is written.
//
// A structural edit — adding, removing, renaming or reordering desk keys — is
// refused while any document of the chain is in flight: those documents sit on
// a desk by position and record desk keys in their approvals, so the edit would
// move them to another stage or orphan their history. Non-structural edits
// (labels, role patterns, required permissions, allowRequester, the chain's
// segregation flag) apply to in-flight documents from their next action, which
// is how an admin tightens a stage.
func (g *GovStore) ReplaceApprovalChain(ctx context.Context, in models.GovApprovalChain) (*models.GovApprovalChain, error) {
	c := models.NormalizeGovChain(in)
	if _, routed := inFlightQuery[c.ChainKey]; !routed {
		return nil, ErrGovNotFound
	}
	if err := models.ValidateGovChain(c); err != nil {
		return nil, err
	}
	// Building the whole matrix with this chain swapped in catches anything
	// only visible across chains, before the write.
	candidate := models.GovernanceChains()
	for i := range candidate {
		if candidate[i].ChainKey == c.ChainKey {
			candidate[i] = c
		}
	}
	if err := models.ValidateGovMatrix(candidate); err != nil {
		return nil, err
	}

	tx, err := g.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// One writer per chain at a time.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('contracts.gov_approval_chains:' || $1))`, c.ChainKey); err != nil {
		return nil, err
	}

	current, err := storedDeskKeys(ctx, tx, c.ChainKey)
	if err != nil {
		return nil, err
	}
	if current == nil {
		// Nothing stored (seed removed by hand): the live matrix is what
		// documents were raised against.
		if live, ok := models.GovernanceChain(c.ChainKey); ok {
			current = live.DeskKeys()
		}
	}
	if !slices.Equal(current, c.DeskKeys()) {
		n, err := chainInFlight(ctx, tx.QueryRow, c.ChainKey)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fmt.Errorf("%w: %d document(s) are still being approved on %q; the desk sequence (%s) cannot change until they finish — labels, role patterns and permissions can",
				ErrGovChainInFlight, n, c.ChainKey, strings.Join(current, " → "))
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO contracts.gov_approval_chains (chain_key, label, terminal_label, no_successive_approver, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (chain_key) DO UPDATE SET
			label = EXCLUDED.label, terminal_label = EXCLUDED.terminal_label,
			no_successive_approver = EXCLUDED.no_successive_approver, updated_at = NOW()`,
		c.ChainKey, c.Label, c.TerminalLabel, c.NoSuccessiveApprover); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM contracts.gov_approval_desks WHERE chain_key = $1`, c.ChainKey); err != nil {
		return nil, err
	}
	for i, d := range c.Desks {
		if _, err := tx.Exec(ctx, `
			INSERT INTO contracts.gov_approval_desks
				(chain_key, position, desk, label, role_patterns, required_perm, min_value, allow_requester)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			c.ChainKey, i+1, d.Desk, d.Label, d.RolePatterns, d.RequiredPerm, d.MinValue, d.AllowRequester); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// Apply immediately, without a restart.
	if err := g.LoadApprovalChains(ctx); err != nil {
		return nil, fmt.Errorf("chain saved but reload failed: %w", err)
	}
	return g.GetApprovalChain(ctx, c.ChainKey)
}

func storedDeskKeys(ctx context.Context, tx pgx.Tx, key string) ([]string, error) {
	rows, err := tx.Query(ctx,
		`SELECT desk FROM contracts.gov_approval_desks WHERE chain_key = $1 ORDER BY position`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
