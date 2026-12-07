import { useMemo } from 'react'
import { Empty } from 'antd'
import ReactECharts from 'echarts-for-react'
import type { EquityPoint } from '../api/types'
import { chartPalette, useTheme } from '../theme/ThemeContext'

interface Props {
  curve: EquityPoint[] | null | undefined
  height?: number
  strategyName?: string // 图例里的策略线名称
  benchmarkName?: string // 图例里的基准线名称
  emptyText?: string
}

// 净值曲线（策略 vs 基准，起始 = 1）；回测、ETF 策略、打板回测共用
export default function NavChart({ curve, height = 420, strategyName = '策略净值', benchmarkName = '沪深300', emptyText = '暂无数据' }: Props) {
  const { mode } = useTheme()
  const c = chartPalette(mode)
  const points = curve ?? []

  // 后端省略取值为 0 的数值字段：缺的记成 null（图上留空），不要让整页在 toFixed 上崩掉
  const num = (v?: number | null): number | null => (typeof v === 'number' && Number.isFinite(v) ? +v.toFixed(4) : null)

  const option = useMemo(
    () => ({
      backgroundColor: 'transparent',
      tooltip: { trigger: 'axis' as const },
      legend: { data: [strategyName, benchmarkName], textStyle: { color: c.text } },
      grid: { left: 56, right: 20, top: 36, bottom: 48 },
      xAxis: { type: 'category' as const, data: points.map((p) => p.date), axisLabel: { color: c.text } },
      yAxis: {
        type: 'value' as const,
        scale: true,
        splitLine: { lineStyle: { color: c.split } },
        axisLabel: { color: c.text, formatter: (v: number) => v.toFixed(2) },
      },
      dataZoom: [{ type: 'inside' as const }],
      series: [
        {
          name: strategyName,
          type: 'line' as const,
          data: points.map((p) => num(p.strategy)),
          showSymbol: false,
          lineStyle: { width: 2, color: c.primary },
          itemStyle: { color: c.primary },
        },
        {
          name: benchmarkName,
          type: 'line' as const,
          data: points.map((p) => num(p.benchmark)),
          showSymbol: false,
          lineStyle: { width: 1, color: c.benchmark },
          itemStyle: { color: c.benchmark },
        },
      ],
    }),
    [points, c, strategyName, benchmarkName],
  )

  if (points.length === 0) {
    return (
      <div style={{ height, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
        <Empty description={emptyText} image={Empty.PRESENTED_IMAGE_SIMPLE} />
      </div>
    )
  }
  return <ReactECharts option={option} style={{ height }} notMerge />
}
