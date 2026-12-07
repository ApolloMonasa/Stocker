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
const TOKEN_KEY = 'stocker-auth-token'
const USER_KEY = 'stocker-auth-user'

export interface AuthUser {
  user_id: number
  username: string
}

export function getAuthUser(): AuthUser | null {
  const t = localStorage.getItem(TOKEN_KEY)
  const raw = localStorage.getItem(USER_KEY)
  if (!t || !raw) return null
  try {
    return JSON.parse(raw) as AuthUser
  } catch {
    return null
  }
}

export function saveAuth(token: string, user: AuthUser) {
  localStorage.setItem(TOKEN_KEY, token)
  localStorage.setItem(USER_KEY, JSON.stringify(user))
}

export function clearAuth() {
  localStorage.removeItem(TOKEN_KEY)
  localStorage.removeItem(USER_KEY)
}

// 所有请求自动携带 Bearer token（未登录则不带，网关按默认用户兼容处理）
api.interceptors.request.use((config) => {
  const t = localStorage.getItem(TOKEN_KEY)
  if (t) config.headers.Authorization = `Bearer ${t}`
  return config
})

export async function register(username: string, password: string): Promise<AuthUser> {
  const resp = await api.post<AuthUser & { token: string }>('/auth/register', { username, password })
  saveAuth(resp.data.token, { user_id: resp.data.user_id, username: resp.data.username })
  return resp.data
}

export async function login(username: string, password: string): Promise<AuthUser> {
  const resp = await api.post<AuthUser & { token: string }>('/auth/login', { username, password })
  saveAuth(resp.data.token, { user_id: resp.data.user_id, username: resp.data.username })
  return resp.data
}

export async function fetchMe(): Promise<AuthUser & { authenticated: boolean }> {
  return (await api.get<AuthUser & { authenticated: boolean }>('/auth/me')).data
}

export async function fetchMeta(): Promise<Meta> {
  return (await api.get<Meta>('/meta')).data
}

export async function fetchRecommendations(week?: string, strategy?: string): Promise<RecommendationsResponse> {
  const params: Record<string, string> = {}
  if (week) params.week = week
  if (strategy) params.strategy = strategy
  return (await api.get<RecommendationsResponse>('/recommendations', { params })).data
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

// 管理令牌（公网部署时由运维在 .env 设置 ADMIN_TOKEN，页面「运行状态」可配置）
export const ADMIN_TOKEN_KEY = 'stocker-admin-token'
function adminHeaders(): Record<string, string> {
  const t = localStorage.getItem(ADMIN_TOKEN_KEY)
  return t ? { 'X-Admin-Token': t } : {}
}

export async function triggerSync(kind: string, extraParams?: Record<string, string>): Promise<AdminActionResponse> {
  return (
    await api.post<AdminActionResponse>('/admin/sync', {}, { params: { kind, ...extraParams }, headers: adminHeaders(), timeout: 600_000 })
  ).data
}

export async function triggerRunStrategy(strategy = 'multi_factor'): Promise<AdminActionResponse> {
  return (await api.post<AdminActionResponse>('/admin/run-strategy', {}, { params: { strategy }, headers: adminHeaders(), timeout: 600_000 })).data
}

export async function triggerTrack(): Promise<AdminActionResponse> {
  return (await api.post<AdminActionResponse>('/admin/track', {}, { headers: adminHeaders() })).data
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
