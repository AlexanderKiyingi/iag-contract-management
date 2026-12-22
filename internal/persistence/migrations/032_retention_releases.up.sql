-- Retention released back to a contractor. Payments already carry the retention
-- held (amount - payable, migration 006); nothing recorded when any of it was
-- let go, so finance had no way to know. One row per release, written in the
-- same transaction as the contract.retention.released event it announces.
-- Safe to run twice.
CREATE TABLE IF NOT EXISTS gov_retention_releases (
    id          TEXT PRIMARY KEY,
    contract_id TEXT NOT NULL REFERENCES gov_contracts(id),
    amount      BIGINT NOT NULL CHECK (amount > 0),
    currency    TEXT NOT NULL DEFAULT '',
    reason      TEXT NOT NULL,
    released_by TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_gov_retention_releases_contract ON gov_retention_releases (contract_id);
