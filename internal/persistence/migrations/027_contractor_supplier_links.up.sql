-- Contractors ↔ the platform supplier master.
--
-- Procurement's vendors are the supplier master: each carries a party_id that
-- finance shares (party.vendor.upserted on iag.commercial). Contractors here
-- were a separate list with no tie to it. gov_contractors.party_id names the
-- supplier a contractor is, and gov_supplier_parties mirrors the master from
-- those events so the contractor form can pick one. Contract payment events
-- carry the party id, so finance files contract payables under the same
-- supplier as its procurement invoices.
ALTER TABLE gov_contractors ADD COLUMN IF NOT EXISTS party_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS gov_contractors_party_id ON gov_contractors (party_id) WHERE party_id <> '';

CREATE TABLE IF NOT EXISTS gov_supplier_parties (
    party_id   TEXT PRIMARY KEY,
    code       TEXT NOT NULL DEFAULT '',
    name       TEXT NOT NULL DEFAULT '',
    email      TEXT NOT NULL DEFAULT '',
    phone      TEXT NOT NULL DEFAULT '',
    currency   TEXT NOT NULL DEFAULT '',
    status     TEXT NOT NULL DEFAULT '',
    source     TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
