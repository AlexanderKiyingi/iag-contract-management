-- Errors the contracts desk hit, kept so people can see them on the Audit log
-- instead of as pop-ups. One row per failure, written by the desk itself.
CREATE TABLE IF NOT EXISTS gov_client_errors (
    id          BIGSERIAL PRIMARY KEY,
    logged_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    user_name   TEXT NOT NULL DEFAULT '',
    area        TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL DEFAULT '',
    message     TEXT NOT NULL DEFAULT '',
    page        TEXT NOT NULL DEFAULT '',
    status      INT  NOT NULL DEFAULT 0,
    contract_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_gov_client_errors_logged_at ON gov_client_errors (logged_at DESC);
