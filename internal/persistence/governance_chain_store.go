package persistence

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

// Governance chains on the platform chain store (APPROVAL_CHAINS_FROM_DB).
//
// What it adds over contracts.gov_approval_chains:
//
//   - versions: a record keeps the version it was raised on ("gov.payment@2")
//     after the chain changes, so a structural edit no longer has to wait for
//     every record in flight to finish;
//   - a change log, and draft then confirm, with a second person for chains
//     that move money;
//   - desks held by exact group names as well as role patterns;
//   - the admin API every other service serves to the iag-admin screen.
//
// The first start with the switch on seeds each chain as version 1 from the
// matrix this instance is enforcing (the stored matrix, as loaded at boot), so
// nothing changes until someone edits a chain. From then on the chain store is
// the source and contracts.gov_approval_* is not read. Turning the switch off
// goes back to those tables, without any edits made in the meantime.

// ChainStoreService is the service name chain-store rows carry.
const ChainStoreService = "contract-management"

type govChainStore struct {
	mu        sync.Mutex
	store     *chainstore.Store
	installed *approvalchain.Engine
}

func (g *GovStore) cs() *govChainStore { return &g.chains }

// UseChainStore switches the governance chains to the chain store and pins the
// records already in flight to the version they are walking. Call once at
// startup, after LoadApprovalChains.
func (g *GovStore) UseChainStore(ctx context.Context) error {
	if err := g.LoadApprovalChains(ctx); err != nil {
		return fmt.Errorf("read the governance matrix for the chain store seed: %w", err)
	}
	live := models.GovernanceChains()
	defaults := make([]chainstore.Default, 0, len(live))
	for _, c := range live {
		d := chainstore.Default{
			Chain: models.GovEngineChain(c),
			// Payments pay out; a variation changes the contract's value (and
			// the budget committed against it); a requisition commits spend.
			// Every chain here moves money, so changing any of them needs a
			// second person.
			MovesMoney: true,
		}
		if c.ChainKey == models.ChainGovPayment {
			// Completing this desk instructs finance to book the payable.
			d.RequiredDesks = []approvalchain.DeskKey{models.PaymentAuthorizationDesk}
		}
		defaults = append(defaults, d)
	}
	// The request chains (general / payment / oral payment, and equipment /
	// vehicle) live in the same store. They are seeded as version 1 from the
	// monolith's chain; nothing routes through them until REQUESTS_ON_PLATFORM.
	defaults = append(defaults, models.RequestChainDefaults()...)
	st, err := chainstore.New(g.pool, ChainStoreService, defaults)
	if err != nil {
		return err
	}
	if err := st.EnsureSchema(ctx); err != nil {
		return err
	}
	if err := st.Seed(ctx); err != nil {
		return err
	}
	c := g.cs()
	c.mu.Lock()
	c.store, c.installed = st, nil
	c.mu.Unlock()
	if err := g.SyncChains(ctx); err != nil {
		return fmt.Errorf("load stored chains: %w", err)
	}
	n, err := g.pinInFlight(ctx)
	if err != nil {
		return fmt.Errorf("pin records in flight: %w", err)
	}
	if n > 0 {
		slog.Info("governance chains: pinned records in flight to their chain version", "records", n)
	}
	return nil
}

// ChainStore is the chain store when APPROVAL_CHAINS_FROM_DB is on, else nil.
func (g *GovStore) ChainStore() *chainstore.Store {
	c := g.cs()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store
}

// SyncChains installs the chain store's current chains into the running
// matrix when another replica (or this one) has changed them since the last
// call. Cheap when nothing changed: the store re-checks at most every 15
// seconds. A no-op with the switch off. On error the matrix last installed
// keeps serving.
func (g *GovStore) SyncChains(ctx context.Context) error {
	c := g.cs()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil {
		return nil
	}
	// Pins are read before the engine: the engine only ever gains versions, so
	// it always holds every version a pin names.
	active, err := c.store.Active(ctx)
	if err != nil {
		return err
	}
	eng, err := c.store.Engine(ctx)
	if err != nil {
		return err
	}
	if eng == c.installed {
		return nil
	}
	pins := make(map[string]string, len(active))
	for _, d := range active {
		pins[d.Key] = chainstore.PinnedKey(d.Key, d.Version)
	}
	if err := models.InstallGovernanceFromEngine(eng, pins); err != nil {
		return err
	}
	c.installed = eng
	return nil
}

// RefreshChains refreshes the matrix before a record is read or raised. A failed
// refresh is logged and the matrix already installed is used: approvals must
// not stop because one freshness check failed.
func (g *GovStore) RefreshChains(ctx context.Context) {
	if err := g.SyncChains(ctx); err != nil {
		slog.Warn("governance chains: refresh from the chain store failed; using the last good chains", "error", err)
	}
}

// chainTables maps each routed chain to its record table.
var chainTables = map[string]string{
	models.ChainGovPayment:     "gov_payments",
	models.ChainGovVariation:   "gov_variations",
	models.ChainGovRequisition: "gov_requisitions",
}

// stepColumn is the column holding each table's per-stage list.
var stepColumn = map[string]string{
	"gov_payments":     "history",
	"gov_variations":   "approvals",
	"gov_requisitions": "approvals",
}

// pinInFlight pins every unpinned record still being approved to the active
// version of its chain, when its stage list is that version's. A record whose
// list differs (an older edit changed the chain under it) is left unpinned and
// keeps following the active version, as it always did.
func (g *GovStore) pinInFlight(ctx context.Context) (int64, error) {
	var total int64
	for _, key := range models.GovernanceChainKeys {
		pin := models.GovernancePin(key)
		chain, ok := models.GovernanceChain(key)
		if pin == "" || !ok {
			continue
		}
		table := chainTables[key]
		col := stepColumn[table]
		rows, err := g.pool.Query(ctx, fmt.Sprintf(
			`SELECT id, ARRAY(SELECT e->>'step' FROM jsonb_array_elements(CASE WHEN jsonb_typeof(%s) = 'array' THEN %s ELSE '[]'::jsonb END) e)
			   FROM %s WHERE chain_key = '' AND %s`,
			col, col, table, inFlightWhere[key]))
		if err != nil {
			return total, err
		}
		var ids []string
		for rows.Next() {
			var id string
			var steps []string
			if err := rows.Scan(&id, &steps); err != nil {
				rows.Close()
				return total, err
			}
			if slices.Equal(steps, chain.DeskKeys()) {
				ids = append(ids, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return total, err
		}
		if len(ids) == 0 {
			continue
		}
		tag, err := g.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET chain_key = $1 WHERE id = ANY($2) AND chain_key = ''`, table), pin, ids)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
	}
	return total, nil
}

// pinsOf reads the chain_key of records, by id. Only called with chains stored:
// with the switch off nothing reads the column, so the responses are the ones
// the service has always produced.
func (g *GovStore) pinsOf(ctx context.Context, table, where string, args ...any) (map[string]string, error) {
	if g.ChainStore() == nil {
		return nil, nil
	}
	rows, err := g.query(ctx, `SELECT id, chain_key FROM `+table+` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, err
		}
		out[id] = key
	}
	return out, rows.Err()
}

// Records come back with the chain version they were raised on, so a screen can
// draw the tracker of the version the record is actually walking. With the
// switch off none of this runs and records are exactly as they were.

func (g *GovStore) scanPaymentPinned(ctx context.Context, row pgx.Row) (*models.GovPayment, error) {
	p, err := scanPayment(row)
	if err == nil && g.ChainStore() != nil {
		if m, perr := g.pinsOf(ctx, "gov_payments", "id = $1", p.ID); perr == nil {
			p.ChainKey = m[p.ID]
		}
	}
	return p, err
}

func (g *GovStore) scanVariationPinned(ctx context.Context, row pgx.Row) (*models.GovVariation, error) {
	v, err := scanVariation(row)
	if err == nil && g.ChainStore() != nil {
		if m, perr := g.pinsOf(ctx, "gov_variations", "id = $1", v.ID); perr == nil {
			v.ChainKey = m[v.ID]
		}
	}
	return v, err
}

func (g *GovStore) scanReqPinned(ctx context.Context, row pgx.Row) (*models.GovRequisition, error) {
	r, err := scanReq(row)
	if err == nil && g.ChainStore() != nil {
		if m, perr := g.pinsOf(ctx, "gov_requisitions", "id = $1", r.ID); perr == nil {
			r.ChainKey = m[r.ID]
		}
	}
	return r, err
}

func (g *GovStore) pinPayments(ctx context.Context, in []models.GovPayment, err error) ([]models.GovPayment, error) {
	if err != nil || len(in) == 0 || g.ChainStore() == nil {
		return in, err
	}
	ids := make([]string, len(in))
	for i := range in {
		ids[i] = in[i].ID
	}
	if m, perr := g.pinsOf(ctx, "gov_payments", "id = ANY($1)", ids); perr == nil {
		for i := range in {
			in[i].ChainKey = m[in[i].ID]
		}
	}
	return in, nil
}

func (g *GovStore) pinVariations(ctx context.Context, in []models.GovVariation, err error) ([]models.GovVariation, error) {
	if err != nil || len(in) == 0 || g.ChainStore() == nil {
		return in, err
	}
	ids := make([]string, len(in))
	for i := range in {
		ids[i] = in[i].ID
	}
	if m, perr := g.pinsOf(ctx, "gov_variations", "id = ANY($1)", ids); perr == nil {
		for i := range in {
			in[i].ChainKey = m[in[i].ID]
		}
	}
	return in, nil
}

func (g *GovStore) pinRequisitions(ctx context.Context, in []models.GovRequisition, err error) ([]models.GovRequisition, error) {
	if err != nil || len(in) == 0 || g.ChainStore() == nil {
		return in, err
	}
	ids := make([]string, len(in))
	for i := range in {
		ids[i] = in[i].ID
	}
	if m, perr := g.pinsOf(ctx, "gov_requisitions", "id = ANY($1)", ids); perr == nil {
		for i := range in {
			in[i].ChainKey = m[in[i].ID]
		}
	}
	return in, nil
}
