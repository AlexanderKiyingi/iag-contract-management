-- A budget line that has been used can no longer be deleted (it has money or
-- requisitions against it), so it needs a way to be retired: Closed. A closed
-- line stays in the register and in every total, and new or edited
-- requisitions cannot be charged to it. Numbered 028 because 027 is taken by
-- the contractor party link (feat/contract-party-link).
ALTER TABLE gov_budgets ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'Open';

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                    WHERE conname = 'gov_budgets_status_check'
                      AND conrelid = 'gov_budgets'::regclass) THEN
        ALTER TABLE gov_budgets ADD CONSTRAINT gov_budgets_status_check
            CHECK (status IN ('Open', 'Closed'));
    END IF;
END $$;
