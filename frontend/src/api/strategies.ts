import { useQuery } from '@tanstack/react-query'
import { fetchStrategies } from './client'
import { BUILTIN_STRATEGY_LABELS, type BasicsStatus, type StrategyInfo } from './types'

// 接口不可达时的兜底：内置三件套，保证旧页面（推荐 / 回测 / 运行状态）仍可使用
const FALLBACK: StrategyInfo[] = Object.entries(BUILTIN_STRATEGY_LABELS).map(([code, name]) => ({
  code,
  name,
  kind: code === 'multi_factor' ? 'stock' : 'stock',
  category: code === 'multi_factor' ? 'factor' : 'ml',
  category_label: code === 'multi_factor' ? '因子模型' : '机器学习',
  description: '',
  source: 'Stocker 内置',
  rule: '',
  risk: '',
  rebalance: 'weekly',
  enabled: true,
  scheduled: code === 'multi_factor',
  needs_basics: false,
  basics_ready: true,
  last_week: '',
  last_count: 0,
  metrics: null,
  primary: '',
}))

// 选股类分组在下拉里的展示顺序
const CATEGORY_ORDER = ['factor', 'ml', 'pick', 'dividend']

/**
 * 策略注册表（缓存 5 分钟）。all 为全部策略；stock / etf / event 按运行方式分类。
 * nameOf(code) 取策略展示名（注册表 → 内置兜底 → 代码本身）。
 */
export function useStrategies() {
  const query = useQuery({ queryKey: ['strategies'], queryFn: fetchStrategies, staleTime: 5 * 60_000 })
  const all = query.data?.strategies ?? FALLBACK
  const stock = all.filter((s) => s.kind === 'stock')
  const etf = all.filter((s) => s.kind === 'etf')
  const event = all.filter((s) => s.kind === 'event')
  const byCode = (code: string) => all.find((s) => s.code === code)
  const nameOf = (code: string) => byCode(code)?.name ?? BUILTIN_STRATEGY_LABELS[code] ?? code
  /** 选股类下拉选项：按类别分组（组内保持注册表顺序） */
  const stockGroups = CATEGORY_ORDER.map((c) => ({
    category: c,
    label: stock.find((s) => s.category === c)?.category_label ?? c,
    items: stock.filter((s) => s.category === c),
  })).filter((g) => g.items.length > 0)
  return { ...query, all, stock, etf, event, byCode, nameOf, stockGroups, basics: query.data?.basics ?? null }
}

/**
 * 每日指标进度说明。ready = 最新截面是否已入库。
 * Tushare 对该接口限 1 次/小时、5 次/天，历史决策日由系统逐日补齐——页面要把"为什么慢"讲清楚。
 */
export function basicsProgressText(b: BasicsStatus | null | undefined, ready: boolean, configured = true): string {
  if (!configured) {
    return '每日指标需要 Tushare Token 和对应接口权限。未配置时不会自动下载，已有数据仍可使用。'
  }
  const next = b?.next_call_at ? `，下次可调用时间 ${b.next_call_at}` : ''
  const used = b ? `最近 24 小时已调用 ${b.recent_calls} 次（每天上限 ${b.max_per_day} 次）${next}` : ''
  if (!ready) {
    return `请确认 Tushare 账号有每日指标权限。服务运行时会按额度自动同步，接口拒绝的调用也可能计数${
      used ? `；${used}` : ''
    }。也可以到「运行状态」单独同步每日指标。`
  }
  const left = (b?.candidates ?? 0) - (b?.have ?? 0)
  return `回测只覆盖已有截面的区间：历史决策日由系统自动逐日补齐${
    left > 0 ? `，还差 ${left} 个` : '，已全部补齐'
  }${used ? `；${used}` : ''}。`
}

/** 是否社区选股 / 红利类策略（推荐列表展示原始指标而不是因子分位） */
export function isPickStrategy(def?: StrategyInfo) {
  return def?.category === 'pick' || def?.category === 'dividend'
}

// 网格策略和买入持有同一只 ETF 对比，其他策略和沪深 300 指数对比。
export function benchmarkName(def?: StrategyInfo) {
  return def?.category === 'grid' ? '持有 ETF' : '沪深300'
}
