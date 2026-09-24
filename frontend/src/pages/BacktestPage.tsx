import { useState } from 'react'
import { Alert, Button, Card, Col, DatePicker, Empty, InputNumber, Row, Space, Statistic, Tag, Typography } from 'antd'
import { PlayCircleOutlined } from '@ant-design/icons'
import dayjs, { type Dayjs } from 'dayjs'
import ReactECharts from 'echarts-for-react'
import { useQuery } from '@tanstack/react-query'
import { api } from '../api/client'
import { chartPalette, useTheme } from '../theme/ThemeContext'
import { STRATEGY_OPTIONS, type BacktestReport, type EquityPoint } from '../api/types'
import { fmtPct, pctColor } from '../utils/format'

export default function BacktestPage() {
  const { mode } = useTheme()
  const c = chartPalette(mode)
  const [start, setStart] = useState<Dayjs | null>(dayjs().subtract(3, 'year'))
  const [end, setEnd] = useState<Dayjs | null>(null)
  const [topN, setTopN] = useState<number | null>(10)
  const [strategy, setStrategy] = useState<string>('multi_factor')
  const [queryKey, setQueryKey] = useState(0)

  const btQuery = useQuery({
    queryKey: ['backtest', queryKey],
    enabled: queryKey > 0,
    queryFn: async () => {
      const params: Record<string, string> = { strategy }
      if (start) params.start_date = start.format('YYYY-MM-DD')
      if (end) params.end_date = end.format('YYYY-MM-DD')
      if (topN) params.top_n = String(topN)
      return (await api.get<BacktestReport>('/backtest', { params, timeout: 600_000 })).data
    },
  })
  const report = btQuery.data
  const curve: EquityPoint[] = report?.equity_curve ?? []

  return (
    <Row gutter={[16, 16]}>
      <Col span={24}>
        <Card>
          <Space wrap size="middle">
            <span>起始：</span>
            <DatePicker value={start} onChange={setStart} allowClear={false} />
            <span>截止：</span>
            <DatePicker value={end} onChange={setEnd} placeholder="至今" />
            <span>持仓数：</span>
            <InputNumber min={5} max={50} value={topN} onChange={setTopN} style={{ width: 80 }} />
            <Button
              type="primary"
              ghost
              icon={<PlayCircleOutlined />}
              loading={btQuery.isFetching}
              onClick={() => setQueryKey((k) => k + 1)}
            >
              运行回测
            </Button>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              logreg/gbdt 为 walk-forward 回测（每 13 周重训模型），耗时数分钟
            </Typography.Text>
          </Space>
          <Space wrap size="middle" style={{ marginTop: 8 }}>
            <span>算法：</span>
            {STRATEGY_OPTIONS.map((o) => (
              <Tag.CheckableTag key={o.code} checked={strategy === o.code} onChange={() => setStrategy(o.code)}>
                {o.label}
              </Tag.CheckableTag>
            ))}
          </Space>
        </Card>
      </Col>

      {report && !report.ok && (
        <Col span={24}>
          <Alert type="warning" showIcon message={report.message || '回测失败'} />
        </Col>
      )}

      <Col span={24}>
        <Card>
          <Row gutter={16}>
            <Col xs={12} md={4}>
              <Statistic
                title="总收益"
                value={report?.ok ? fmtPct(report.total_return) : '—'}
                valueStyle={{ color: report?.ok ? pctColor(report.total_return) : undefined }}
              />
            </Col>
            <Col xs={12} md={4}>
              <Statistic
                title="年化收益"
                value={report?.ok ? fmtPct(report.annual_return) : '—'}
                valueStyle={{ color: report?.ok ? pctColor(report.annual_return) : undefined }}
              />
            </Col>
            <Col xs={12} md={4}>
              <Statistic title="最大回撤" value={report?.ok ? `-${report.max_drawdown.toFixed(1)}%` : '—'} />
            </Col>
            <Col xs={12} md={4}>
              <Statistic title="周度胜率" value={report?.ok ? `${(report.win_rate * 100).toFixed(1)}%` : '—'} />
            </Col>
            <Col xs={12} md={4}>
              <Statistic
                title="沪深300 同期"
                value={report?.ok ? fmtPct(report.benchmark_return) : '—'}
                valueStyle={{ color: report?.ok ? pctColor(report.benchmark_return) : undefined }}
              />
            </Col>
            <Col xs={12} md={4}>
              <Statistic title="超额收益" value={report?.ok ? fmtPct(report.total_return - report.benchmark_return) : '—'} />
            </Col>
            <Col xs={12} md={4}>
              <Statistic
                title="年化夏普"
                value={report?.ok && Number.isFinite(report.sharpe) ? report.sharpe.toFixed(2) : '—'}
              />
            </Col>
          </Row>
        </Card>
      </Col>

      <Col span={24}>
        <Card title="净值曲线（vs 沪深 300，起始=1）">
          {curve.length === 0 ? (
            <div style={{ height: 420, display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
              <Empty
                description={report?.ok === false ? '无法生成曲线' : '设置参数后点击「运行回测」'}
                image={Empty.PRESENTED_IMAGE_SIMPLE}
              />
            </div>
          ) : (
            <ReactECharts
              option={{
                backgroundColor: 'transparent',
                tooltip: { trigger: 'axis' },
                legend: { data: ['策略净值', '沪深300'], textStyle: { color: c.text } },
                grid: { left: 56, right: 20, top: 36, bottom: 48 },
                xAxis: { type: 'category', data: curve.map((p) => p.date), axisLabel: { color: c.text } },
                yAxis: { type: 'value', scale: true, splitLine: { lineStyle: { color: c.split } }, axisLabel: { color: c.text } },
                dataZoom: [{ type: 'inside' }],
                series: [
                  {
                    name: '策略净值',
                    type: 'line',
                    data: curve.map((p) => +p.strategy.toFixed(4)),
                    showSymbol: false,
                    lineStyle: { width: 2, color: c.primary },
                    itemStyle: { color: c.primary },
                  },
                  {
                    name: '沪深300',
                    type: 'line',
                    data: curve.map((p) => +p.benchmark.toFixed(4)),
                    showSymbol: false,
                    lineStyle: { width: 1, color: c.benchmark },
                    itemStyle: { color: c.benchmark },
                  },
                ],
              }}
              style={{ height: 420 }}
              notMerge
            />
          )}
        </Card>
      </Col>
    </Row>
  )
}
