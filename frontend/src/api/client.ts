import axios from 'axios'
import type {
  AdminActionResponse,
  BarsResponse,
  Meta,
  OptimizeRequest,
  OptimizeResult,
  PerformanceSummary,
  RecommendationsResponse,
  RunsResponse,
  StockDetail,
} from './types'

// 开发环境经 Vite 代理到 gateway:8080；生产由 gateway 托管前端静态文件
export const api = axios.create({
  baseURL: '/api/v1',
  timeout: 60_000,
})

export async function fetchMeta(): Promise<Meta> {
  return (await api.get<Meta>('/meta')).data
}

export async function fetchRecommendations(week?: string, strategy?: string): Promise<RecommendationsResponse> {
  const params: Record<string, string> = {}
  if (week) params.week = week
  if (strategy) params.strategy = strategy
  return (await api.get<RecommendationsResponse>('/recommendations', { params })).data
}

export async function fetchPerformance(): Promise<PerformanceSummary> {
  return (await api.get<PerformanceSummary>('/recommendations/performance')).data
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

// 管理令牌（公网部署时由运维在 .env 设置 ADMIN_TOKEN，页面「运行状态」可配置）
export const ADMIN_TOKEN_KEY = 'stocker-admin-token'
function adminHeaders(): Record<string, string> {
  const t = localStorage.getItem(ADMIN_TOKEN_KEY)
  return t ? { 'X-Admin-Token': t } : {}
}

export async function triggerSync(kind: string): Promise<AdminActionResponse> {
  return (await api.post<AdminActionResponse>('/admin/sync', {}, { params: { kind }, headers: adminHeaders(), timeout: 600_000 })).data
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
