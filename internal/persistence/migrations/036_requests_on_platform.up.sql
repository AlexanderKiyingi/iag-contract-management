-- General, payment (IPC), oral-payment and equipment / vehicle requests get an
-- owner on the platform.
--
-- Until the switch-over (REQUESTS_ON_PLATFORM) the ERP monolith approves these
-- requests and clone loader 21 copies its decisions into gov_general_requests.
-- That table was built for the old four-stage layout (PM -> GM -> CEO ->
-- Accounts), so the monolith's CSOO and CFO approvals, the steps a senior
-- approval skipped, an admin's override, an amendment and the payment
-- confirmation had nowhere to land. They do now.
--
-- One table serves every request type, as in the monolith since its requests
-- merge: the record's category picks the chain (General, Payment (IPC) and Oral
-- payment follow request.general; Equipment / vehicle follows
-- request.equipment). gov_equipment_requests (021) is the monolith's retired
-- pre-merge equipment entity and stays as history.
--
-- Additive and idempotent; nothing here is read while the switch is off except
-- by the read-only request API. Names are left unqualified like the migrations
-- that follow 020: production keeps gov_general_requests in public, a fresh
-- database creates it in contracts.

ALTER TABLE gov_general_requests
    ADD COLUMN IF NOT EXISTS approved_by_csoo        TEXT,
    ADD COLUMN IF NOT EXISTS approved_by_csoo_at     TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS approved_by_cfo         TEXT,
    ADD COLUMN IF NOT EXISTS approved_by_cfo_at      TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS paid_by                 TEXT,
    ADD COLUMN IF NOT EXISTS paid_at                 TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS payment_reference       TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS settled_without_payment BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS submitted_at            TIMESTAMPTZ,
    -- senior skip-ahead: the steps a CSOO / CFO / CEO approval jumped over
    ADD COLUMN IF NOT EXISTS skipped_steps           TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS skipped_by              TEXT,
    ADD COLUMN IF NOT EXISTS skipped_by_step         TEXT,
    ADD COLUMN IF NOT EXISTS skipped_at              TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS skipped_reason          TEXT NOT NULL DEFAULT '',
    -- an administrator acting on a step in place of its desk
    ADD COLUMN IF NOT EXISTS admin_override_by       TEXT,
    ADD COLUMN IF NOT EXISTS admin_override_step     TEXT,
    ADD COLUMN IF NOT EXISTS admin_override_action   TEXT,
    ADD COLUMN IF NOT EXISTS admin_override_at       TIMESTAMPTZ,
    -- returned for amendment, and the amount before any revision
    ADD COLUMN IF NOT EXISTS amended_by              TEXT,
    ADD COLUMN IF NOT EXISTS amended_at              TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS amendment_reason        TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS amended_return_to       TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS original_amount         NUMERIC(18,4),
    -- fields the payment and equipment / vehicle forms carry
    ADD COLUMN IF NOT EXISTS project_name            TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS phase                   TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS payee                   TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS request_type            TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS return_on               DATE,
    ADD COLUMN IF NOT EXISTS issued_on               DATE,
    ADD COLUMN IF NOT EXISTS issued_by               TEXT,
    ADD COLUMN IF NOT EXISTS returned_on             DATE,
    -- who raised it, as a stable identity (the session email): maker-checker
    -- compares on this. Empty on rows the monolith loader wrote, which carry
    -- only created_by (a name).
    ADD COLUMN IF NOT EXISTS created_by_id           TEXT NOT NULL DEFAULT '',
    -- the approval chain version the request walks ("request.general@2");
    -- empty follows the chain's active version
    ADD COLUMN IF NOT EXISTS chain_key               TEXT NOT NULL DEFAULT '',
    -- set by every write made on the platform. The monolith loader must leave
    -- a row with this set alone: from then on the platform is its owner.
    ADD COLUMN IF NOT EXISTS platform_edited_at      TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_gov_general_requests_requested_by ON gov_general_requests (requested_by);
CREATE INDEX IF NOT EXISTS idx_gov_general_requests_department   ON gov_general_requests (department);

-- Every step taken on a request on the platform, in order: the audit trail, and
-- the signatures the one-approver-per-request rule reads. `standing` is true
-- for an approval that still counts; returning a request for amendment turns
-- off the approval it undoes.
CREATE TABLE IF NOT EXISTS gov_request_steps (
    id          BIGSERIAL PRIMARY KEY,
    request_id  UUID NOT NULL,
    reference   TEXT NOT NULL,
    action      TEXT NOT NULL,
    desk        TEXT NOT NULL DEFAULT '',
    desk_label  TEXT NOT NULL DEFAULT '',
    by_name     TEXT NOT NULL DEFAULT '',
    by_id       TEXT NOT NULL DEFAULT '',
    by_role     TEXT NOT NULL DEFAULT '',
    comment     TEXT NOT NULL DEFAULT '',
    override    BOOLEAN NOT NULL DEFAULT FALSE,
    skipped     TEXT NOT NULL DEFAULT '',
    from_status TEXT NOT NULL DEFAULT '',
    to_status   TEXT NOT NULL DEFAULT '',
    standing    BOOLEAN NOT NULL DEFAULT FALSE,
    at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_gov_request_steps_request ON gov_request_steps (request_id, id);
