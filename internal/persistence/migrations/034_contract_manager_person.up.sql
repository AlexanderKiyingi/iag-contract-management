-- The person who manages a contract, picked from HR's staff list.
--
-- `pm` already holds a name (typed by hand until now) and stays the name shown
-- everywhere. These say who that is in HR and where approval notices about the
-- contract go. Both stay blank for names typed before this: nobody is matched
-- by name, so nobody is written to who was not chosen.
--
-- Table name left unqualified like the migrations that created it: production
-- keeps it in public, a fresh database creates it in contracts.
ALTER TABLE gov_contracts ADD COLUMN IF NOT EXISTS manager_employee_no TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_contracts ADD COLUMN IF NOT EXISTS manager_email       TEXT NOT NULL DEFAULT '';
