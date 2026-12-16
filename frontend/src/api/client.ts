import axios from 'axios'
import type {
  AdminActionResponse,
  BacktestReport,
  BarsResponse,
  EtfStrategyDetail,
  GridPlan,
  LimitUpBacktest,
  LimitUpResponse,
  Meta,
  OptimizeRequest,
  OptimizeResult,
  PerformanceSummary,
  RecommendationsResponse,
  RunsResponse,
  StockDetail,
  StrategiesResponse,
} from './types'

// 开发环境经 Vite 代理到 gateway:8080；生产由 gateway 托管前端静态文件
export const api = axios.create({
  baseURL: '/api/v1',
  timeout: 60_000,
})

// ---------- 登录态 ----------
// 升级时清除旧版本保存在浏览器中的凭据。
for (const key of ['stocker-auth-token', 'stocker-auth-user', 'stocker-admin-token']) localStorage.removeItem(key)

export interface AuthUser {
  user_id: number
  username: string
}

api.interceptors.response.use(undefined, (error) => {
  const status = error.response?.status
  const checkSession = status === 401 || status === 502 || status === 503 || status === 504 || error.code === 'ERR_NETWORK'
  if (checkSession && !error.config?.url?.startsWith('/auth/')) {
    window.dispatchEvent(new Event('stocker-session-check'))
  }
  return Promise.reject(error)
})

export async function authenticate(mode: 'register' | 'login', username: string, password: string): Promise<AuthUser> {
  return (await api.post<AuthUser>(`/auth/${mode}`, { username, password })).data
}

export async function fetchMe(): Promise<AuthUser | null> {
  const r = await api.get<AuthUser>('/auth/me', { timeout: 8000, validateStatus: (s) => s === 200 || s === 401 })
  return r.status === 200 ? r.data : null
}

export async function logout() {
  await api.post('/auth/logout', {}, { validateStatus: (s) => s === 204 || s === 401 })
}

export async function fetchMeta(): Promise<Meta> {
  return (await api.get<Meta>('/meta')).data
}

export async function fetchRecommendations(week?: string, strategy?: string): Promise<RecommendationsResponse> {
  const params: Record<string, string> = {}
  if (week) params.week = week
  if (strategy) params.strategy = strategy
  const data = (await api.get<RecommendationsResponse>('/recommendations', { params })).data
  // proto3 会省略零分。只还原已返回的指标，缺少的指标和未到期的收益仍留空。
  for (const rec of data.recommendations ?? []) {
    rec.score ??= 0
    for (const factor of rec.factors ?? []) factor.score ??= 0
  }
  return data
}

// 绩效按策略统计；strategy 为空时后端取 multi_factor
export async function fetchPerformance(strategy?: string): Promise<PerformanceSummary> {
  return (
    await api.get<PerformanceSummary>('/recommendations/performance', { params: strategy ? { strategy } : {} })
  ).data
}

export async function fetchStock(code: string): Promise<StockDetail> {
  return (await api.get<StockDetail>(`/stocks/${code}`)).data
}

export async function fetchBars(code: string, limit = 500): Promise<BarsResponse> {
  return (await api.get<BarsResponse>(`/stocks/${code}/bars`, { params: { limit, adjusted: 'true' } })).data
}

export async function fetchRuns(limit = 30): Promise<RunsResponse> {
  return (await api.get<RunsResponse>('/runs', { params: { limit } })).data
}

// 后端按 proto3 序列化，取值为 0 的数值字段会被整个省略。对页面来说 0 是有效取值
//（例如全程空仓的策略收益 0%、回撤 0%），不是"没有数据"——这里统一补成 0。
const SUMMARY_NUM_KEYS = [
  'total_return',
  'annual_return',
  'max_drawdown',
  'win_rate',
  'benchmark_return',
  'sharpe',
] as const

type SummaryLike = Partial<Record<(typeof SUMMARY_NUM_KEYS)[number], number>>

function withZeros<T extends SummaryLike>(r: T): T {
  for (const k of SUMMARY_NUM_KEYS) {
    if (typeof r[k] !== 'number' || Number.isNaN(r[k] as number)) (r as unknown as Record<string, unknown>)[k] = 0
  }
  return r
}

const LIMITUP_NUM_KEYS = [
  'trades',
  'days',
  'avg_ret',
  'win_rate',
  'total_return',
  'annual_return',
  'max_drawdown',
  'benchmark_return',
  'sharpe',
  'skipped_buy',
  'skipped_sell',
] as const

// 回测接口（GET /backtest）：选股类与 ETF 策略共用
export async function fetchBacktest(params: Record<string, string>): Promise<BacktestReport> {
  const r = (await api.get<BacktestReport>('/backtest', { params, timeout: 600_000 })).data
  return withZeros(r)
}

export async function triggerSync(kind: string, extraParams?: Record<string, string>): Promise<AdminActionResponse> {
  return (
    await api.post<AdminActionResponse>('/admin/sync', {}, { params: { kind, ...extraParams }, timeout: 600_000 })
  ).data
}

export async function triggerRunStrategy(strategy = 'multi_factor'): Promise<AdminActionResponse> {
  return (await api.post<AdminActionResponse>('/admin/run-strategy', {}, { params: { strategy }, timeout: 600_000 })).data
}

export async function triggerTrack(): Promise<AdminActionResponse> {
  return (await api.post<AdminActionResponse>('/admin/track', {})).data
}

export async function optimizePortfolio(req: OptimizeRequest): Promise<OptimizeResult> {
  return (await api.post<OptimizeResult>('/portfolio/optimize', req, { timeout: 180_000 })).data
}

// ---------- 社区策略 ----------
// 策略注册表：选股类、ETF 类、事件类的元数据与当前状态（ETF 类附带当前信号与近一年回测概览）
export async function fetchStrategies(): Promise<StrategiesResponse> {
  const r = (await api.get<StrategiesResponse>('/strategies', { timeout: 120_000 })).data
  for (const s of r.strategies ?? []) {
    if (s.backtest_year) withZeros(s.backtest_year)
  }
  // 每日指标进度里的数值同样会被省略零值
  if (r.basics) {
    const b = r.basics as unknown as Record<string, unknown>
    for (const k of ['snapshots', 'candidates', 'have', 'recent_calls', 'max_per_day']) {
      if (typeof b[k] !== 'number') b[k] = 0
    }
  }
  return r
}

// ETF 策略详情：当前目标 + 区间回测 + 目标变化记录（网格策略附带网格计划）
export async function fetchEtfStrategy(code: string, startDate?: string, endDate?: string): Promise<EtfStrategyDetail> {
  const params: Record<string, string> = {}
  if (startDate) params.start_date = startDate
  if (endDate) params.end_date = endDate
  const r = (await api.get<EtfStrategyDetail>(`/etf-strategies/${code}`, { params, timeout: 120_000 })).data
  if (r.backtest) withZeros(r.backtest)
  return r
}

// 网格计划：按预算换算的各档挂单参考
export async function fetchGridPlan(code: string, budget?: number): Promise<{ plan: GridPlan }> {
  return (await api.get<{ plan: GridPlan }>(`/etf-strategies/${code}/grid`, { params: budget ? { budget } : {} })).data
}

// 涨停监测：某日收盘封板名单（date 为空取最新交易日）
export async function fetchLimitUps(date?: string): Promise<LimitUpResponse> {
  return (await api.get<LimitUpResponse>('/limit-up', { params: date ? { date } : {} })).data
}

// 打板「次日开盘买」可执行口径回测
export async function fetchLimitUpBacktest(variant: string, startDate?: string, endDate?: string): Promise<LimitUpBacktest> {
  const params: Record<string, string> = { variant }
  if (startDate) params.start_date = startDate
  if (endDate) params.end_date = endDate
  const r = (await api.get<LimitUpBacktest>('/limit-up/backtest', { params, timeout: 300_000 })).data
  for (const k of LIMITUP_NUM_KEYS) {
    if (typeof r[k] !== 'number' || Number.isNaN(r[k])) (r as unknown as Record<string, unknown>)[k] = 0
  }
  return r
}
