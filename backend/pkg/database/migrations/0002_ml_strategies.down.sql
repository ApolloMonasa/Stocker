DELETE FROM recommendations WHERE strategy_id IN (SELECT id FROM strategies WHERE code IN ('logreg', 'gbdt'));
DELETE FROM strategy_runs WHERE strategy_id IN (SELECT id FROM strategies WHERE code IN ('logreg', 'gbdt'));
DELETE FROM strategies WHERE code IN ('logreg', 'gbdt');
