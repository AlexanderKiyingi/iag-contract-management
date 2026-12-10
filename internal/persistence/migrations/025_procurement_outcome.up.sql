-- Procurement re-approves every governance requisition before money moves
-- (a contract-management approval no longer imports as "Approved"). These
-- columns hold procurement's decision, delivered by the
-- procurement.governance_requisition.approved / .rejected events.
--   procurement_status: '' (never sent / pre-dates this), 'Awaiting procurement approval',
--                       'Procurement approved', 'Procurement rejected'
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS procurement_status TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS procurement_requisition_id TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS procurement_doc_no TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS procurement_decided_by TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS procurement_decided_at TIMESTAMPTZ;
ALTER TABLE gov_requisitions ADD COLUMN IF NOT EXISTS procurement_note TEXT NOT NULL DEFAULT '';

-- Dedupe ledger for the Kafka consumer (platform-go events.PostgresDedupe).
CREATE TABLE IF NOT EXISTS contracts.processed_events (
    event_id     TEXT PRIMARY KEY,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
