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
