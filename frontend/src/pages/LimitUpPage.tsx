import { useState } from 'react'
import { Alert, Button, Card, Col, DatePicker, Row, Segmented, Select, Space, Statistic, Table, Tag, Typography } from 'antd'
import { PlayCircleOutlined } from '@ant-design/icons'
import dayjs, { type Dayjs } from 'dayjs'
import { Link } from 'react-router-dom'
import { useMutation, useQuery } from '@tanstack/react-query'
import { fetchLimitUpBacktest, fetchLimitUps } from '../api/client'
import type { ColumnsType } from 'antd/es/table'
import type { LimitUpItem } from '../api/types'
import { fmtAmountWan, fmtPct, fmtPrice, pctColor } from '../utils/format'
import NavChart from '../components/NavChart'

const KIND_LABEL: Record<string, { text: string; color: string }> = {
  yizi: { text: '一字板', color: 'red' },
  t: { text: 'T 字板', color: 'volcano' },
  normal: { text: '普通板', color: 'default' },
}

const RANGES = [
  { label: '近 3 月', value: 90 },
  { label: '近 6 月', value: 180 },
  { label: '近 1 年', value: 365 },
]

// 涨停监测（打板）：某日收盘封板的名单、连板数与形态，以及「次日开盘买」这一可执行口径的回测
export default function LimitUpPage() {
  const [date, setDate] = useState<Dayjs | null>(null)
  const [variant, setVariant] = useState('first')
  const [days, setDays] = useState(180)
  const [hasRun, setHasRun] = useState(false)

  const upsQuery = useQuery({
    queryKey: ['limit-up', date],
    queryFn: () => fetchLimitUps(date ? date.format('YYYY-MM-DD') : undefined),
  })
  const items = upsQuery.data?.items ?? []
  const variants = upsQuery.data?.variants ?? []

  const backtest = useMutation({
    mutationFn: ({ variant, startDate }: { variant: string; startDate: string }) =>
      fetchLimitUpBacktest(variant, startDate),
  })
  const bt = backtest.data

  function runBacktest() {
    setHasRun(true)
    backtest.mutate({ variant, startDate: dayjs().subtract(days, 'day').format('YYYY-MM-DD') })
  }

  const columns: ColumnsType<LimitUpItem> = [
    {
      title: '代码',
      dataIndex: 'code',
      width: 100,
      render: (code: string) => <Link to={`/stocks/${code}`}>{code}</Link>,
    },
    { title: '名称', dataIndex: 'name', width: 110 },
    { title: '行业', dataIndex: 'industry', width: 120, ellipsis: true, responsive: ['lg'] },
    { title: '连板数', dataIndex: 'streak', width: 90, sorter: (a, b) => a.streak - b.streak, defaultSortOrder: 'descend' },
    {
      title: '形态',
      dataIndex: 'kind',
      width: 90,
      render: (k: string) => <Tag color={KIND_LABEL[k]?.color}>{KIND_LABEL[k]?.text ?? k}</Tag>,
    },
    { title: '收盘价', dataIndex: 'close', width: 90, align: 'right', render: (v: number) => fmtPrice(v) },
    { title: '涨幅', dataIndex: 'pct_chg', width: 85, align: 'right', render: (v: number) => <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> },
    { title: '涨停幅度', dataIndex: 'limit_pct', width: 95, align: 'right', render: (v: number) => `${v}%` },
    { title: '成交额', dataIndex: 'amount', width: 100, align: 'right', render: (v: number) => fmtAmountWan(v) },
  ]

  const curVariant = variants.find((v) => v.code === variant)

  return (
    <Row gutter={[16, 16]}>
      <Col span={24}>
        <Alert
          type="warning"
          showIcon
          message="打板的回测数字大多不可信：好板排不到，排得到的多半要炸"
          description="封得死的涨停板买不到，能轻松成交的往往封单薄。按「封板价成交」回测等于假设每次都买到了好板。这里只采用可执行口径：次日开盘买入、再次日开盘卖出。近两个月这一口径为 -33% ~ -45%（同期沪深 300 为 -6.4%）。本页只做分析，不代客下单。"
        />
      </Col>

      <Col xs={24} xxl={11}>
        <Card
          title={`涨停名单${upsQuery.data?.date ? `（${upsQuery.data.date} 收盘）` : ''}`}
          extra={
            <DatePicker
              value={date}
              onChange={setDate}
              placeholder="最新交易日"
              allowClear
              disabledDate={(d) => d.isAfter(dayjs(), 'day')}
            />
          }
        >
          <Row gutter={8} style={{ marginBottom: 12 }}>
            <Col span={6}>
              <Statistic title="封板家数" value={items.length} />
            </Col>
            <Col span={6}>
              <Statistic title="连板（≥2 板）" value={items.filter((i) => i.streak >= 2).length} />
            </Col>
            <Col span={6}>
              <Statistic title="一字板" value={items.filter((i) => i.kind === 'yizi').length} />
            </Col>
            <Col span={6}>
              <Statistic title="首板（非一字）" value={items.filter((i) => i.streak === 1 && i.kind !== 'yizi').length} />
            </Col>
          </Row>
          <Table<LimitUpItem>
            rowKey="code"
            size="small"
            columns={columns}
            dataSource={items}
            loading={upsQuery.isLoading}
            pagination={{ pageSize: 12, size: 'small' }}
            scroll={{ x: 'max-content' }}
            locale={{ emptyText: '这一天没有收盘封板的股票（或行情尚未同步）' }}
          />
        </Card>
      </Col>

      <Col xs={24} xxl={13}>
        <Card
          title="「次日开盘买」回测"
          extra={
            <Space wrap>
              <Select
                value={variant}
                onChange={(value) => {
                  setVariant(value)
                  backtest.reset()
                }}
                style={{ minWidth: 170 }}
                options={variants.map((v) => ({ value: v.code, label: v.name }))}
              />
              <Segmented
                options={RANGES}
                value={days}
                onChange={(value) => {
                  setDays(value)
                  backtest.reset()
                }}
              />
              <Button
                type="primary"
                ghost
                icon={<PlayCircleOutlined />}
                loading={backtest.isPending}
                onClick={runBacktest}
              >
                运行回测
              </Button>
            </Space>
          }
        >
          <Typography.Paragraph type="secondary" style={{ fontSize: 12 }}>
            口径：{curVariant?.rule ?? '—'}。信号日收盘封板 → 次日开盘等权买入 → 再次日开盘卖出；每日满仓轮动，单边费率 5bps；
            次日一字涨停开盘的买不进，再次日跌停开盘的按收盘价卖出。净值从首个买入日以 1 起算，每笔收益记在卖出日。
          </Typography.Paragraph>
          {bt && !bt.ok && <Alert type="warning" showIcon message={bt.message || '回测失败'} />}
          {bt?.ok && (
            <>
              <Row gutter={16} style={{ marginBottom: 12 }}>
                <Col xs={12} md={6}>
                  <Statistic title="区间收益" value={fmtPct(bt.total_return)} valueStyle={{ color: pctColor(bt.total_return) }} />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic title="单笔平均" value={fmtPct(bt.avg_ret)} valueStyle={{ color: pctColor(bt.avg_ret) }} />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic title="单笔胜率" value={`${(bt.win_rate * 100).toFixed(1)}%`} />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic title="成交笔数" value={bt.trades} suffix={<Typography.Text type="secondary" style={{ fontSize: 12 }}> / {bt.days} 天</Typography.Text>} />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic title="最大回撤" value={`-${bt.max_drawdown.toFixed(1)}%`} />
                </Col>
                <Col xs={12} md={6}>
                  <Statistic title="同期沪深300" value={fmtPct(bt.benchmark_return)} valueStyle={{ color: pctColor(bt.benchmark_return) }} />
                </Col>
              </Row>
              <NavChart curve={bt.equity_curve} strategyName={`${variants.find((v) => v.code === bt.variant)?.name ?? bt.variant}（次日开盘买）`} height={320} />
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                买不进 {bt.skipped_buy} 笔（次日一字涨停开盘）；卖不出 {bt.skipped_sell} 笔（跌停开盘，改按收盘价卖）。
              </Typography.Text>
            </>
          )}
          {backtest.isError && <Alert type="error" showIcon message="回测请求失败，请重新运行。" />}
          {backtest.isIdle && (hasRun
            ? <Alert type="info" showIcon message="参数已更改，请重新运行回测。" />
            : <Typography.Paragraph type="secondary">选择口径与区间后点击「运行回测」。</Typography.Paragraph>
          )}
        </Card>
      </Col>
    </Row>
  )
}

