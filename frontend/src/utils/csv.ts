import type { Recommendation } from '../api/types'
import { FACTOR_LABELS } from '../api/types'

// 导出当前推荐列表为 CSV（UTF-8 BOM，Excel 直接打开不乱码），方便手动下单对照
export function exportRecommendationsCSV(week: string, recs: Recommendation[]) {
  const headers = ['代码', '名称', '行业', '综合分', '推荐价', '近1周%', '近1月%', '至今%']
  const factorKeys = Object.keys(FACTOR_LABELS)
  headers.push(...factorKeys.map((k) => FACTOR_LABELS[k]))

  const factorMap = (r: Recommendation): Record<string, number | undefined> => {
    const m: Record<string, number | undefined> = {}
    for (const f of r.factors ?? []) m[f.name] = f.score
    return m
  }

  const rows = recs.map((r) => {
    const fm = factorMap(r)
    return [
      r.stock_code,
      r.stock_name,
      r.industry,
      r.score.toFixed(3),
      r.price_at_rec.toFixed(2),
      r.tracked ? r.ret_week?.toFixed(2) : '',
      r.tracked ? r.ret_month?.toFixed(2) : '',
      r.tracked ? r.ret_to_date?.toFixed(2) : '',
      ...factorKeys.map((k) => (fm[k] != null ? (fm[k] as number).toFixed(3) : '')),
    ].join(',')
  })

  const csv = '\uFEFF' + [headers.join(','), ...rows].join('\r\n')
  const blob = new Blob([csv], { type: 'text/csv;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `stocker-${week}.csv`
  a.click()
  URL.revokeObjectURL(url)
}
