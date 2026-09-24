UPDATE strategies
SET params = params || '{"weights": {"momentum_20": 0.15, "momentum_60": 0.15, "value": 0.2, "quality": 0.2, "growth": 0.15, "low_vol": 0.15}}'::jsonb
WHERE code = 'multi_factor';

UPDATE strategies
SET params = params - 'retrain_every'
WHERE code IN ('logreg', 'gbdt');
