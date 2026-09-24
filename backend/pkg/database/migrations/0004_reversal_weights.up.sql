-- multi_factor 加入短期反转因子组（7 组权重归一）；
-- logreg/gbdt 补 retrain_every（walk-forward 回测的模型重训间隔，周）
UPDATE strategies
SET params = params || '{"weights": {"momentum_20": 0.13, "momentum_60": 0.13, "value": 0.18, "quality": 0.18, "growth": 0.13, "low_vol": 0.13, "reversal": 0.12}}'::jsonb
WHERE code = 'multi_factor';

UPDATE strategies
SET params = params || '{"retrain_every": 13}'::jsonb
WHERE code IN ('logreg', 'gbdt');
