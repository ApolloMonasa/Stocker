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
  ret_week: number
  ret_month: number
  ret_to_date: number
  tracked: boolean
}

export interface RecommendationsResponse {
  week: string
  recommendations: Recommendation[]
}

export interface WeekPerformance {
  week: string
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

// 算法定义（与后端 strategies 表对应）
export const STRATEGY_OPTIONS = [
  { code: 'multi_factor', label: '等权多因子', desc: '6 组因子行业内分位等权合成' },
  { code: 'logreg', label: '逻辑回归', desc: '二分类：预测下周跑赢沪深300 概率' },
  { code: 'gbdt', label: '梯度提升树', desc: '直方图 GBDT 二分类（LightGBL 风格）' },
] as const
