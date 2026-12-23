-- The approval chain version a governance record was raised on.
--
-- With APPROVAL_CHAINS_FROM_DB on, the payment / variation / requisition chains
-- are versioned in the platform chain store (approval_chains, keyed by service),
-- and a record keeps walking the version it started on after the chain is
-- changed: "gov.payment@2". Empty means the record is not pinned and follows
-- the chain's active version, which is how every record behaved before.
--
-- Additive, idempotent, and unread while the switch is off. Table names are
-- left unqualified like the migrations that created them: production keeps
-- these tables in public, a fresh database creates them in contracts.
ALTER TABLE gov_payments     ADD COLUMN IF NOT EXISTS chain_key TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_variations   ADD COLUMN IF NOT EXISTS chain_key TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS chain_key TEXT NOT NULL DEFAULT '';
