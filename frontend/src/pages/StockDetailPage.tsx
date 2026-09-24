import { Card, Col, Descriptions, Empty, Row, Skeleton, Table, Tag } from 'antd'
import { useParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import ReactECharts from 'echarts-for-react'
import type { ColumnsType } from 'antd/es/table'
import { fetchBars, fetchStock } from '../api/client'
import type { Bar, Financial } from '../api/types'
import { chartPalette, useTheme } from '../theme/ThemeContext'
import { fmtPct, fmtPrice, pctColor } from '../utils/format'

export default function StockDetailPage() {
  const { code = '' } = useParams()
  const stockQuery = useQuery({ queryKey: ['stock', code], queryFn: () => fetchStock(code), enabled: !!code })
  const barsQuery = useQuery({
    queryKey: ['bars', code],
    queryFn: () => fetchBars(code, 500),
    enabled: !!code,
  })

  const stock = stockQuery.data
  const bars = barsQuery.data?.bars ?? []

  const finColumns: ColumnsType<Financial> = [
    { title: '报告期', dataIndex: 'report_period', width: 110 },
    { title: '公告日', dataIndex: 'announce_date', width: 110 },
    { title: 'EPS(元)', dataIndex: 'eps', align: 'right', render: (v: number) => fmtPrice(v) },
    { title: 'BPS(元)', dataIndex: 'bps', align: 'right', render: (v: number) => fmtPrice(v) },
    { title: 'ROE%', dataIndex: 'roe', align: 'right', render: (v: number) => fmtPct(v) },
    {
      title: '营收同比', dataIndex: 'revenue_yoy', align: 'right',
      render: (v: number) => <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span>,
    },
    {
      title: '利润同比', dataIndex: 'profit_yoy', align: 'right',
      render: (v: number) => <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span>,
    },
    { title: '毛利率%', dataIndex: 'gross_margin', align: 'right', render: (v: number) => fmtPct(v) },
  ]

  return (
    <>
      <Card style={{ marginBottom: 16 }}>
        {stockQuery.isLoading ? (
          <Skeleton paragraph={{ rows: 1 }} />
        ) : stock ? (
          <>
            <span style={{ fontSize: 18, fontWeight: 600, marginRight: 12 }}>
              {stock.name} <span style={{ color: 'var(--text-2)', fontSize: 14 }}>{stock.code}</span>
            </span>
            {stock.is_st && <Tag color="red">ST</Tag>}
            <Descriptions size="small" column={4} style={{ marginTop: 12 }}>
              <Descriptions.Item label="交易所">
                {stock.exchange === 'SH' ? '上交所' : stock.exchange === 'SZ' ? '深交所' : stock.exchange}
              </Descriptions.Item>
              <Descriptions.Item label="行业">{stock.industry || '—'}</Descriptions.Item>
              <Descriptions.Item label="上市日期">{stock.list_date || '—'}</Descriptions.Item>
            </Descriptions>
          </>
        ) : (
          <Empty description={`未找到 ${code}（需先完成股票列表同步）`} image={Empty.PRESENTED_IMAGE_SIMPLE} />
        )}
      </Card>

      <Card title="K 线（前复权）" style={{ marginBottom: 16 }}>
        {barsQuery.isLoading ? (
          <Skeleton.Node active style={{ height: 360, width: '100%' }} />
        ) : bars.length === 0 ? (
          <div style={{ height: 360, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
            <Empty description="暂无行情数据（需先回填日线）" image={Empty.PRESENTED_IMAGE_SIMPLE} />
          </div>
        ) : (
          <KLineChart bars={bars} />
        )}
      </Card>

      <Card title="财务指标（按报告期，公告日对齐）">
        <Row>
          <Col span={24} style={{ overflowX: 'auto' }}>
            <Table<Financial>
              rowKey={(r) => `${r.stock_code}-${r.report_period}`}
              columns={finColumns}
              dataSource={stock?.financials ?? []}
              pagination={false}
              size="small"
              locale={{ emptyText: <Empty description="暂无财务数据（需先同步财务指标）" image={Empty.PRESENTED_IMAGE_SIMPLE} /> }}
            />
          </Col>
        </Row>
      </Card>
    </>
  )
}

// KLineChart：蜡烛图 + MA5/20/60 + 成交量副图（配色随主题）
function KLineChart({ bars }: { bars: Bar[] }) {
  const { mode } = useTheme()
  const c = chartPalette(mode)

  const dates = bars.map((b) => b.trade_date)
  const kdata = bars.map((b) => [b.open, b.close, b.low, b.high])
  const volumes = bars.map((b, i) => ({
    value: b.volume,
    itemStyle: { color: bars[i].close >= bars[i].open ? c.volumeUp : c.volumeDown },
  }))
  const closes = bars.map((b) => b.close)
  const ma = (n: number) =>
    closes.map((_, i) => (i < n - 1 ? '-' : +(closes.slice(i - n + 1, i + 1).reduce((s, v) => s + v, 0) / n).toFixed(2)))

  const option = {
    backgroundColor: 'transparent',
    tooltip: { trigger: 'axis', axisPointer: { type: 'cross' } },
    legend: { data: ['K线', 'MA5', 'MA20', 'MA60'], textStyle: { color: c.text }, top: 0 },
    grid: [
      { left: 56, right: 20, top: 32, height: '58%' },
      { left: 56, right: 20, top: '76%', height: '16%' },
    ],
    xAxis: [
      { type: 'category', data: dates, boundaryGap: true, axisLine: { lineStyle: { color: c.axis } }, axisLabel: { color: c.text } },
      { type: 'category', gridIndex: 1, data: dates, axisLabel: { show: false }, axisLine: { lineStyle: { color: c.axis } } },
    ],
    yAxis: [
      { scale: true, splitLine: { lineStyle: { color: c.split } }, axisLabel: { color: c.text } },
      { gridIndex: 1, splitLine: { show: false }, axisLabel: { show: false } },
    ],
    dataZoom: [
      { type: 'inside', xAxisIndex: [0, 1], start: 60, end: 100 },
      { type: 'slider', xAxisIndex: [0, 1], bottom: 0, height: 18, borderColor: c.axis, textStyle: { color: c.text } },
    ],
    series: [
      {
        name: 'K线',
        type: 'candlestick',
        data: kdata,
        itemStyle: { color: c.up, color0: c.down, borderColor: c.up, borderColor0: c.down },
      },
      { name: 'MA5', type: 'line', data: ma(5), showSymbol: false, lineStyle: { width: 1 }, itemStyle: { color: c.ma[0] } },
      { name: 'MA20', type: 'line', data: ma(20), showSymbol: false, lineStyle: { width: 1 }, itemStyle: { color: c.ma[1] } },
      { name: 'MA60', type: 'line', data: ma(60), showSymbol: false, lineStyle: { width: 1 }, itemStyle: { color: c.ma[2] } },
      { name: '成交量', type: 'bar', xAxisIndex: 1, yAxisIndex: 1, data: volumes },
    ],
  }

  return <ReactECharts option={option} style={{ height: 460 }} notMerge />
}
