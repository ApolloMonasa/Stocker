-- 统一三算法推荐数量为 10 只（周频手动调仓场景）
UPDATE strategies
SET params = jsonb_set(params, '{top_n}', '10'::jsonb)
WHERE code IN ('multi_factor', 'logreg', 'gbdt');
