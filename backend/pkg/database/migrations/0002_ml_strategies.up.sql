-- ML 策略注册：逻辑回归 / 梯度提升树
-- 推荐存 recommendations（按 strategy_id 隔离），切换算法即读各自记录（天然持久化）。

INSERT INTO strategies (code, name, params, enabled)
VALUES ('logreg', '逻辑回归（下周跑赢基准概率）', '{
  "algo": "logreg",
  "epochs": 80,
  "lr": 0.5,
  "l2": 0.0001,
  "top_n": 15,
  "industry_cap": 3
}'::jsonb, TRUE)
ON CONFLICT (code) DO NOTHING;

INSERT INTO strategies (code, name, params, enabled)
VALUES ('gbdt', '梯度提升树（直方图 GBDT）', '{
  "algo": "gbdt",
  "n_trees": 300,
  "lr": 0.05,
  "max_depth": 5,
  "min_leaf": 40,
  "subsample": 0.8,
  "colsample": 0.8,
  "top_n": 15,
  "industry_cap": 3
}'::jsonb, TRUE)
ON CONFLICT (code) DO NOTHING;
