-- Removes one test record, PRJ-0013 "MENELIK", copied from the old system by
-- the catch-up run of 2026-12-20 (scripts/erp-clone loader 29). It is Active,
-- so the service refuses to delete it: a real contract would be terminated.
--
-- It goes only if id, number, name and zero value all match and nothing is
-- recorded against it. On any other database this does nothing. No event is
-- sent, and none is needed: it has no project, and Procurement never copied it.
DELETE FROM gov_contracts c
 WHERE c.id = 'GCT-154BCB2E'
   AND c.number = 'PRJ-0013'
   AND btrim(c.name) = 'MENELIK'
   AND c.value = 0
   AND NOT EXISTS (SELECT 1 FROM gov_milestones         x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_payments           x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_variations         x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_obligations        x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_closeouts          x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_progress_reports   x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_retention_releases x WHERE x.contract_id = c.id)
   AND NOT EXISTS (SELECT 1 FROM gov_challenges         x WHERE x.contract_id IN (c.id, c.number))
   AND NOT EXISTS (SELECT 1 FROM gov_requisitions       x WHERE x.linked_contract IN (c.id, c.number));
