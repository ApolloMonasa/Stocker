// 与 gateway REST API 对应的类型定义（proto JSON 序列化为 camelCase）

export interface Meta {
  name: string
  week: string
  user_id: number
}

export interface FactorScore {
  name: string
  score: number
}

export interface Recommendation {
  stock_code: string
  stock_name: string
  industry: string
  score: number
  factors: FactorScore[]
  price_at_rec: number
  ret_week?: number
  ret_month?: number
  ret_to_date?: number
  tracked: boolean
}

export interface RecommendationsResponse {
  week: string
  decision_date?: string
  buy_date?: string
  week_relation?: 'current' | 'previous' | 'older'
  recommendations: Recommendation[]
}

export interface WeekPerformance {
  week: string
  decision_date?: string
  total: number
  tracked: number
  avg_ret_week: number
  win_rate_week: number
  avg_ret_month: number
  win_rate_month: number
}

export interface PerformanceSummary {
  weeks: WeekPerformance[] | null
  overall_avg_ret_week: number
  overall_win_rate_week: number
}

export interface Bar {
  trade_date: string
  open: number
  high: number
  low: number
  close: number
  volume: number
  amount: number
}

export interface BarsResponse {
  bars: Bar[] | null
}

export interface Financial {
  stock_code: string
  report_period: string
  announce_date: string
  eps: number
  bps: number
  roe: number
  revenue_yoy: number
  profit_yoy: number
  gross_margin: number
}

export interface StockDetail {
  code: string
  name: string
  exchange: string
  industry: string
  list_date: string
  is_st: boolean
  financials: Financial[] | null
}

export interface EquityPoint {
  date: string
  strategy: number
  benchmark: number
}

export interface BacktestReport {
  ok: boolean
  message: string
  equity_curve: EquityPoint[] | null
  total_return: number
  annual_return: number
  max_drawdown: number
  win_rate: number
  benchmark_return: number
  sharpe: number
  phase_returns?: number[] // 「每 N 个交易日检查一次」的 ETF 策略：检查日平移 0 ~ N-1 天各自的区间收益；第 1 个与本回测相同
  random_returns?: number[] // 「换一批股票」的对照（仅选股类策略）：每个决策日从全部候选里随机抽同样只数、重复 30 次的区间收益（升序）
  random_candidates?: number // 随机对照里每个决策日的候选平均数
  blocked_buys?: number // 调仓日开盘涨停（或停牌）买不进的笔数：这部分资金空置到下次调仓（仅选股类策略）
  deferred_sells?: number // 调仓日停牌或开盘跌停没能按期卖出的笔数：之后每个交易日开盘再试
}

export interface RunItem {
  id: number
  kind: string
  status: 'running' | 'success' | 'failed'
  detail: string
  started_at: string
  finished_at: string
}

export interface RunsResponse {
  runs: RunItem[] | null
}

export interface AdminActionResponse {
  run_id?: number
  week?: string
  recommended?: number
  updated?: number
  kind?: string
  message?: string
}

// 组合优化（POST /portfolio/optimize）
export interface OptimizeRequest {
  codes: string[]
  budget: number
  auto_pick?: boolean
  lookback_weeks?: number
  max_weight?: number
}

export interface PortfolioAsset {
  code: string
  name: string
  industry: string
  weight: number
  price: number
  shares: number
  amount: number
  actual_weight: number
  exp_ret_week: number
  short_sample: boolean
}

export interface OptimizeResult {
  assets: PortfolioAsset[] | null
  sharpe: number
  exp_ret_annual: number
  vol_annual: number
  equal_weight_sharpe: number
  cash_left: number
  weeks_used: number
  subsets_evaluated: number
}

export const FACTOR_LABELS: Record<string, string> = {
  momentum_20: '动量·20日',
  momentum_60: '动量·60日',
  value: '估值',
  quality: '质量',
  growth: '成长',
  low_vol: '低波动',
  reversal: '短期反转',
  idio_vol: '特质波动（低为佳）',
  turnover: '量能趋势',
}

// ---- 社区策略（GET /strategies 等；字段名与 proto 一致，snake_case）----

export interface MetricDef {
  key: string // 推荐明细（factors）里的键
  label: string
  unit: string // "%" | "亿" | ""（原值）
}

export interface EtfHolding {
  code: string
  name: string
  weight: number // 目标权重，和为 1
}

// EtfSignal ETF 策略的目标持仓；date 为信号日（下一交易日开盘执行）
export interface EtfSignal {
  date: string
  kind: string // asset 持有单一标的 | cash 空仓 | fallback 避险标的 | weights 配置 | grid 网格
  assets: EtfHolding[] | null
  note: string
  metrics: Record<string, number> | null
}

export interface BacktestSummary {
  ok: boolean
  message: string
  start_date: string
  end_date: string
  total_return: number // 百分数
  annual_return: number
  max_drawdown: number // 正数百分数
  win_rate: number // 周度胜率 0~1
  benchmark_return: number
  sharpe: number
  phase_returns?: number[] // 同 BacktestReport.phase_returns
}

export interface StrategyInfo {
  code: string
  name: string
  kind: 'stock' | 'etf' | 'event' | string // stock 选股类 | etf 择时轮动类 | event 事件类
  category: string // factor / ml / pick / dividend / timing / rotation / alloc / grid / event
  category_label: string
  description: string
  source: string
  rule: string
  risk: string
  rebalance: string // weekly | monthly | daily
  enabled: boolean
  scheduled: boolean // 是否随定时任务自动运行
  needs_basics: boolean // 依赖每日指标（股息率 / 市值）
  basics_ready: boolean
  last_week: string
  last_count: number
  metrics: MetricDef[] | null
  primary: string
  signal?: EtfSignal | null // etf 类：当前目标
  backtest_year?: BacktestSummary | null // etf 类：近一年回测概览
}

// 每日指标（股息率 / 市值）截面补到了哪一步。
// Tushare 对该接口限 1 次/小时、5 次/天（滚动 24 小时，被拒的调用同样计数），历史决策日由系统逐日补齐。
export interface BasicsStatus {
  latest: string // 最新一个已有完整截面的交易日（空 = 还没有任何截面）
  snapshots: number // 已有完整截面的日期数
  candidates: number // 需要补的决策日总数（每周、每月的最后一个交易日）
  have: number // 其中已有完整截面的个数
  recent_calls: number // 最近 24 小时已调用次数（含被拒的）
  max_per_day: number
  next_call_at: string // 下次可调用时间；空 = 现在就可以
}

export interface StrategiesResponse {
  strategies: StrategyInfo[] | null
  basics?: BasicsStatus | null
}

export interface EtfSwitch {
  date: string // 执行日
  target: EtfSignal
}

export interface EtfStrategyDetail {
  strategy?: StrategyInfo
  signal?: EtfSignal
  backtest?: BacktestReport
  switches?: EtfSwitch[] | null
  grid_plan?: GridPlan | null
}

export interface GridLevel {
  side: string // buy | sell
  price: number
  shares: number // 向下取整到 100 份
  amount: number
}

export interface GridPlan {
  code: string
  name: string
  anchor_date: string
  anchor_price: number
  base_price: number
  step_pct: number
  base_pct: number
  unit_amount: number
  position_pct: number
  nav: number
  next_buy_price: number
  next_sell_price: number
  buys: number
  sells: number
  levels: GridLevel[] | null
}

export interface LimitUpItem {
  code: string
  name: string
  industry: string
  close: number
  prev_close: number
  pct_chg: number
  limit_pct: number
  streak: number // 连板数（含当日）
  kind: string // yizi 一字板 | t T字板 | normal 普通板
  amount: number
}

export interface LimitUpVariant {
  code: string
  name: string
  rule: string
}

export interface LimitUpResponse {
  date: string
  items: LimitUpItem[] | null
  variants: LimitUpVariant[] | null
}

export interface LimitUpBacktest {
  ok: boolean
  message: string
  variant: string
  equity_curve: EquityPoint[] | null
  trades: number
  days: number
  avg_ret: number // 单笔毛收益均值 %
  win_rate: number // 单笔胜率 0~1
  total_return: number
  annual_return: number
  max_drawdown: number
  benchmark_return: number
  sharpe: number
  skipped_buy: number
  skipped_sell: number
}

// 内置策略的展示名（注册表接口不可达时的兜底；完整列表以 GET /strategies 为准）
export const BUILTIN_STRATEGY_LABELS: Record<string, string> = {
  multi_factor: '等权多因子',
  logreg: '逻辑回归',
  gbdt: '梯度提升树',
}
