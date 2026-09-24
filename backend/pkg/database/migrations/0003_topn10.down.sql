UPDATE strategies
SET params = jsonb_set(params, '{top_n}', '15'::jsonb)
WHERE code IN ('multi_factor', 'logreg', 'gbdt');
