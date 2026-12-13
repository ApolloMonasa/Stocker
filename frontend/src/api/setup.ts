import { useEffect, useRef } from 'react'
import { isAxiosError } from 'axios'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from './client'

export type TokenSource = 'none' | 'local' | 'environment'
export type TokenAction = 'save' | 'clear' | 'check'
export interface DataStatus {
  token_source: TokenSource
  stocks: number
  index_date: string
  calendar_date: string
  bars_date: string
  bars_stocks: number
  bars_current: number
  financial_stocks: number
  etfs: number
  etf_total: number
  basics_date: string
  history_years: number
  syncing: boolean
}

export interface SetupStep {
  kind: string
  status: 'pending' | 'running' | 'skipped' | 'waiting' | 'warning' | 'interrupted' | 'success' | 'failed'
  run_id?: number
  week?: string
  message?: string
}

export interface Initialization {
  id: number
  status: 'running' | 'success' | 'partial' | 'failed' | 'interrupted'
  steps: SetupStep[]
  started_at: string
  finished_at?: string
}

interface SetupStatus {
  data: DataStatus
  initialization: Initialization | null
}

export function hasInitialData(data: DataStatus) {
  return !!(data.stocks && data.index_date && data.calendar_date && data.bars_date &&
    data.bars_stocks * 10 >= data.stocks * 9 && data.financial_stocks * 10 >= data.stocks * 9)
}

async function fetchSetup(): Promise<SetupStatus> {
  const { data: result } = await api.get<SetupStatus>('/setup')
  // proto3 省略零值，空库的数量和日期也要明确。
  const defaults: DataStatus = {
    token_source: 'none', stocks: 0, bars_stocks: 0, bars_current: 0, financial_stocks: 0, etfs: 0, etf_total: 0,
    history_years: 5, index_date: '', calendar_date: '', bars_date: '', basics_date: '', syncing: false,
  }
  return { ...result, data: { ...defaults, ...result.data } }
}

export async function startInitialization() {
  return (await api.post<{ run_id: number; message: string }>('/admin/initialize', {})).data
}

export async function configureTushare(action: TokenAction, token?: string) {
  // 凭证仅在保存时随请求体提交，不放入 URL、查询缓存或浏览器存储。
  return (await api.post<{ message: string }>('/admin/tushare', { action, token })).data
}

export function actionError(error: unknown) {
  if (isAxiosError(error)) return String(error.response?.data?.message || '连接超时或服务不可用，请刷新查看当前状态')
  return error instanceof Error ? error.message : '操作失败，请重试'
}

// 初始化步骤和运行记录共用提示。隐藏底层的请求地址，保留页码、额度、重试时间等可操作信息。
export function describeSyncMessage(message = '') {
  if (/tushare \w+:.*(?:token|HTTP 401)/i.test(message)) {
    return 'Tushare 凭证可能已失效，请在「管理 Tushare」中验证当前配置。'
  }
  if (/tushare daily_basic.*(?:权限|积分|HTTP 403)/i.test(message)) {
    return '此账号没有每日指标（daily_basic）权限，请在 Tushare 官网核对权限。其他策略可继续使用。'
  }
  if (/tushare stock_basic.*(?:频率|超限|HTTP 429)/i.test(message)) {
    return 'Tushare 股票列表接口已限流，东方财富也未返回完整名单。请等额度恢复后重试。'
  }
  if (/tushare stock_basic.*(?:权限|积分|HTTP 403)/i.test(message)) {
    return '此账号没有股票列表（stock_basic）权限，东方财富也未返回完整名单。请核对权限或稍后重试。'
  }
  if (/tushare trade_cal.*(?:权限|积分|HTTP 403)/i.test(message)) {
    return 'Tushare 未授权获取未来交易日历（trade_cal），已有指数行情仍可使用。'
  }
  if (message.includes('备用股票列表') && message.includes('eastmoney:')) {
    const page = message.match(/东方财富股票列表第 (\d+) 页/)?.[1]
    const primary = page ? `股票列表在第 ${page} 页中断` : '未获取到完整股票列表'
    const hint = message.includes('tushare:') ? '请检查网络和股票列表权限，稍后重试。' : '请稍后重试，也可配置有股票列表权限的 Tushare 账号。'
    return `${primary}，东财备用名单也暂不可用。${hint}`
  }
  if (/https?:\/\/|connection reset|unexpected EOF|context deadline exceeded/i.test(message)) {
    const symbol = message.match(/(?:etf\s+|指数\s*)(\d{6})/i)?.[1]
    return (symbol ? symbol + ' ' : '') + '未能连接行情接口，请检查网络或稍后重试。'
  }
  return message.replace(/^(?:eastmoney|tushare):\s*/i, '').replace(/\s*\[已隐藏\]/g, '')
}

export function useSetup(enabled = true, monitor = false) {
  const client = useQueryClient()
  const query = useQuery({
    queryKey: ['setup'],
    queryFn: fetchSetup,
    enabled,
    refetchInterval: (q) =>
      q.state.data?.initialization?.status === 'running' || q.state.data?.data.syncing
        ? 3500
        : monitor ? 20_000 : false,
  })
  const run = query.data?.initialization
  const data = query.data?.data
  // 每次批量写入都会更新进度，只在阶段切换或同步完成时刷新耗时的策略和图表请求。
  const revision = data && [run?.id, run?.status, data.token_source, data.syncing, data.basics_date,
    run?.status === 'running' ? run.steps.find(s => s.status === 'running')?.kind
      : data.syncing ? '' : [data.index_date, data.bars_date, data.etfs, data.financial_stocks].join('/')].join('/')
  const last = useRef<string>()
  useEffect(() => {
    if (!enabled || !revision) return
    if (last.current && last.current !== revision) {
      for (const key of ['runs', 'strategies', 'recommendations', 'performance', 'etf-strategy', 'grid-plan', 'limit-up', 'bars', 'stock']) {
        void client.invalidateQueries({ queryKey: [key] })
      }
    }
    last.current = revision
  }, [client, enabled, revision])
  return query
}
