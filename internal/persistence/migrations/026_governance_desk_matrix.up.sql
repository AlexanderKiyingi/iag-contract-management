-- Governance approval desk matrix (gov.payment / gov.variation / gov.requisition).
--
-- Until now the three chains were Go constants and every desk accepted any
-- caller holding the module's coarse <module>.update permission. The matrix is
-- now data: one row per desk, each naming the permission that signs it. The
-- service loads it at boot and on POST /v1/governance/approval-chains/reload,
-- and edits go through PUT /v1/governance/approval-chains/:chain.
--
-- Desk keys and labels are exactly the stage labels the chains have always
-- had: stored approvals record the desk key as their `step` string, so every
-- existing record keeps matching.
--
-- Tables are created schema-qualified in `contracts` (this service's schema):
-- the database is shared across services, and nothing here relies on looking a
-- constraint or index up by name. Additive and idempotent: IF NOT EXISTS
-- tables, seed rows ON CONFLICT DO NOTHING (an admin's later edits survive a
-- re-run).
--
-- Permissions seeded (contracts.approve_<chain>_<stage>), registered with auth
-- at boot; grant them in auth before deploying, or nobody but admins can sign:
--   contracts.approve_payment_pm_approval
--   contracts.approve_payment_finance_review
--   contracts.approve_payment_payment_authorization
--   contracts.approve_payment_paid
--   contracts.approve_variation_project_manager
--   contracts.approve_variation_department_head
--   contracts.approve_variation_procurement
--   contracts.approve_variation_management
--   contracts.approve_requisition_project_manager
--   contracts.approve_requisition_department_head
--   contracts.approve_requisition_finance
--   contracts.approve_requisition_management

CREATE SCHEMA IF NOT EXISTS contracts;

CREATE TABLE IF NOT EXISTS contracts.gov_approval_chains (
    chain_key              TEXT PRIMARY KEY,
    label                  TEXT NOT NULL DEFAULT '',
    terminal_label         TEXT NOT NULL DEFAULT 'Approved',
    no_successive_approver BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS contracts.gov_approval_desks (
    chain_key       TEXT NOT NULL REFERENCES contracts.gov_approval_chains (chain_key) ON DELETE CASCADE,
    position        INT NOT NULL,
    desk            TEXT NOT NULL,
    label           TEXT NOT NULL,
    role_patterns   TEXT[] NOT NULL DEFAULT '{.+}',
    required_perm   TEXT NOT NULL,
    min_value       BIGINT NOT NULL DEFAULT 0,
    allow_requester BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (chain_key, desk)
);

INSERT INTO contracts.gov_approval_chains (chain_key, label, terminal_label, no_successive_approver) VALUES
    ('gov.payment', 'PM Approval → Finance Review → Payment Authorization → Paid', 'Paid', TRUE),
    ('gov.variation', 'Project Manager → Department Head → Procurement → Management', 'Approved', TRUE),
    ('gov.requisition', 'Project Manager → Department Head → Finance → Management', 'Approved', TRUE)
ON CONFLICT (chain_key) DO NOTHING;

INSERT INTO contracts.gov_approval_desks
    (chain_key, position, desk, label, role_patterns, required_perm, min_value, allow_requester) VALUES
    ('gov.payment', 1, 'PM Approval', 'PM Approval', '{.+}', 'contracts.approve_payment_pm_approval', 0, TRUE),
    ('gov.payment', 2, 'Finance Review', 'Finance Review', '{.+}', 'contracts.approve_payment_finance_review', 0, TRUE),
    ('gov.payment', 3, 'Payment Authorization', 'Payment Authorization', '{.+}', 'contracts.approve_payment_payment_authorization', 0, TRUE),
    ('gov.payment', 4, 'Paid', 'Paid', '{.+}', 'contracts.approve_payment_paid', 0, TRUE),
    ('gov.variation', 1, 'Project Manager', 'Project Manager', '{.+}', 'contracts.approve_variation_project_manager', 0, TRUE),
    ('gov.variation', 2, 'Department Head', 'Department Head', '{.+}', 'contracts.approve_variation_department_head', 0, TRUE),
    ('gov.variation', 3, 'Procurement', 'Procurement', '{.+}', 'contracts.approve_variation_procurement', 0, TRUE),
    ('gov.variation', 4, 'Management', 'Management', '{.+}', 'contracts.approve_variation_management', 0, TRUE),
    ('gov.requisition', 1, 'Project Manager', 'Project Manager', '{.+}', 'contracts.approve_requisition_project_manager', 0, TRUE),
    ('gov.requisition', 2, 'Department Head', 'Department Head', '{.+}', 'contracts.approve_requisition_department_head', 0, TRUE),
    ('gov.requisition', 3, 'Finance', 'Finance', '{.+}', 'contracts.approve_requisition_finance', 0, TRUE),
    ('gov.requisition', 4, 'Management', 'Management', '{.+}', 'contracts.approve_requisition_management', 0, TRUE)
ON CONFLICT (chain_key, desk) DO NOTHING;
