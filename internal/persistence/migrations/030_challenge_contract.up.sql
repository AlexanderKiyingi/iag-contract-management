-- A challenge can now name the contract it is about, so a contract's page can
-- list its own challenges. '' means a report-wide challenge, as before.
ALTER TABLE gov_challenges ADD COLUMN IF NOT EXISTS contract_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_gov_challenges_contract ON gov_challenges (contract_id) WHERE contract_id <> '';
