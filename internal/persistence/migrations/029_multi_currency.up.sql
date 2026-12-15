-- Contracts in several currencies, with exchange rates as finance keeps them:
-- units of the base currency (UGX) per 1 unit of the foreign one. 0 means
-- "no rate known"; nothing converts 1:1 by default.
--
-- A contract has a main currency (currency) and rate (exchange_rate), both
-- editable. An approved variation priced in another currency adds its amount
-- to other_values in that currency, e.g. {"USD": 40000}; `value` stays the
-- main-currency value every existing consumer reads.
ALTER TABLE gov_contracts ADD COLUMN IF NOT EXISTS other_values JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE gov_contracts ADD COLUMN IF NOT EXISTS exchange_rate NUMERIC(20,6) NOT NULL DEFAULT 0;
UPDATE gov_contracts SET exchange_rate = 1
 WHERE exchange_rate = 0 AND COALESCE(NULLIF(currency, ''), 'UGX') = 'UGX';

-- Each variation, milestone and payment names its own currency, so changing a
-- contract's main currency later does not relabel money already recorded.
ALTER TABLE gov_variations ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_variations ADD COLUMN IF NOT EXISTS exchange_rate NUMERIC(20,6) NOT NULL DEFAULT 0;
ALTER TABLE gov_milestones ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '';
ALTER TABLE gov_payments   ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '';

-- Existing rows are in their contract's currency at its rate.
UPDATE gov_variations v
   SET currency = COALESCE(NULLIF(c.currency, ''), 'UGX'),
       exchange_rate = CASE WHEN v.exchange_rate = 0 THEN c.exchange_rate ELSE v.exchange_rate END
  FROM gov_contracts c WHERE v.contract_id = c.id AND v.currency = '';
UPDATE gov_milestones m SET currency = COALESCE(NULLIF(c.currency, ''), 'UGX')
  FROM gov_contracts c WHERE m.contract_id = c.id AND m.currency = '';
UPDATE gov_payments p SET currency = COALESCE(NULLIF(c.currency, ''), 'UGX')
  FROM gov_contracts c WHERE p.contract_id = c.id AND p.currency = '';
