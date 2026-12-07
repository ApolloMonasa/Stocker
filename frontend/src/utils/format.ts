// 展示格式化工具。涨跌颜色遵循 A 股惯例：红涨绿跌。
// 返回 CSS 变量，随黑白主题自动切换（图表 canvas 用 chartPalette 取具体色值）。
export const UP_COLOR = 'var(--up-color)'
export const DOWN_COLOR = 'var(--down-color)'
export const FLAT_COLOR = 'var(--text-2)'
export const PRIMARY_COLOR = 'var(--primary)'

export function fmtPct(v?: number | null, digits = 2): string {
  if (v == null || Number.isNaN(v)) return '—'
  return `${v > 0 ? '+' : ''}${v.toFixed(digits)}%`
}

export function pctColor(v?: number | null): string {
  if (v == null || Number.isNaN(v)) return FLAT_COLOR
  if (v > 0) return UP_COLOR
  if (v < 0) return DOWN_COLOR
  return FLAT_COLOR
}

export function fmtPrice(v?: number | null, digits = 2): string {
  if (v == null || Number.isNaN(v)) return '—'
  return v.toFixed(digits)
}

export function fmtAmountYi(v?: number | null): string {
  if (v == null || Number.isNaN(v)) return '—'
  return `${(v / 1e8).toFixed(2)} 亿`
}

/** 策略明细里的原始指标：按单位格式化（ "%" 百分数、"亿" 亿元、"rank" 名次，其余两位小数）。 */
export function fmtMetric(v: number | null | undefined, unit?: string): string {
  if (v == null || Number.isNaN(v)) return '—'
  if (unit === 'rank') return `第 ${v} 名`
  if (unit === '%') return `${v.toFixed(2)}%`
  if (unit === '亿') return `${v.toFixed(1)} 亿`
  if (unit === '日') return `${v} 日`
  return Number.isInteger(v) ? String(v) : v.toFixed(3)
}

/** 成交额 / 市值：亿元口径的金额 */
export function fmtAmountWan(v?: number | null): string {
  if (v == null || Number.isNaN(v)) return '—'
  if (Math.abs(v) >= 1e8) return `${(v / 1e8).toFixed(2)} 亿`
  if (Math.abs(v) >= 1e4) return `${(v / 1e4).toFixed(0)} 万`
  return v.toFixed(0)
}
