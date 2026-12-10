import { useLayoutEffect, useMemo, useState } from 'react'
import { Alert, App, Button, Card, Col, Empty, InputNumber, Progress, Row, Space, Statistic, Switch, Table, Tag, Typography } from 'antd'
import { CalculatorOutlined } from '@ant-design/icons'
import ReactECharts from 'echarts-for-react'
import type { ColumnsType } from 'antd/es/table'
import { Link } from 'react-router-dom'
import { useMutation } from '@tanstack/react-query'
import { optimizePortfolio } from '../api/client'
import type { OptimizeResult, PortfolioAsset, Recommendation } from '../api/types'
import { fmtPrice } from '../utils/format'
import { useTheme } from '../theme/ThemeContext'

// 饼图定性配色（亮暗两主题都可读的玻璃感色板）
const PIE_COLORS = [
  '#4d6bfe', '#a78bfa', '#38bdf8', '#34d399', '#fbbf24',
  '#fb7185', '#22d3ee', '#a3e635', '#f472b6', '#94a3b8',
]

const fmtMoney = (v: number) => `¥${Math.round(v).toLocaleString('zh-CN')}`

interface Props {
  recs: Recommendation[]
  selectedCodes: string[]
}

export default function PortfolioOptimizer({ recs, selectedCodes }: Props) {
  const { message } = App.useApp()
  const [budget, setBudget] = useState<number>(100000)
  const [autoPick, setAutoPick] = useState(false)
  const [hasRun, setHasRun] = useState(false)
  const { mutate, reset, data: result, isPending, isIdle } = useMutation({ mutationFn: optimizePortfolio })
  const codes = autoPick ? recs.map((r) => r.stock_code) : selectedCodes
  const codeList = codes.join(',')
  const canRun = codes.length >= 2 && budget >= 10000

  // 勾选来自父页面。参数改变时在绘制前清空结果，同时解除对上一次请求的订阅。
  useLayoutEffect(() => {
    reset()
  }, [budget, autoPick, codeList, reset])

  const run = () => {
    setHasRun(true)
    mutate({ codes, budget, auto_pick: autoPick }, {
      onSuccess: (res) => {
        message.success(autoPick
          ? `自动选出 ${res.assets?.length ?? 0} 只（评估 ${res.subsets_evaluated} 个可行子集）`
          : '最优配比已计算')
      },
      onError: (error) => {
        const msg = (error as { response?: { data?: { message?: string } } }).response?.data?.message
        message.error(msg ?? error.message ?? '计算失败')
      },
    })
  }

  if (recs.length === 0) return null

  return (
    <Card
      title={
        <Space>
          <span>组合优化</span>
          <Typography.Text type="secondary" style={{ fontWeight: 400, fontSize: 12 }}>
            最优夏普配比 + 整手资金分配（买入前在此确定每只买多少）
          </Typography.Text>
        </Space>
      }
    >
      <Space wrap size="middle" style={{ marginBottom: 16 }}>
        <span>
          <Typography.Text type="secondary">预算：</Typography.Text>
          <InputNumber
            value={budget}
            min={10000}
            step={10000}
            formatter={(v) => `${(Number(v) ?? 0).toLocaleString('zh-CN')}`}
            parser={(t) => Number((t ?? '').replace(/[^\d]/g, ''))}
            onChange={(v) => setBudget(v ?? 0)}
            style={{ width: 140 }}
            addonAfter="元"
          />
        </span>
        <span>
          <Typography.Text type="secondary">自动选股：</Typography.Text>
          <Switch size="small" checked={autoPick} onChange={setAutoPick} />
          <Typography.Text type="secondary" style={{ marginLeft: 8, fontSize: 12 }}>
            {autoPick ? '按预算从全部推荐中挑选夏普最高的子集（忽略勾选）' : '对勾选的股票计算最优配比'}
          </Typography.Text>
        </span>
        {!autoPick && (
          <span>
            <Typography.Text type="secondary">已选：</Typography.Text>
            {selectedCodes.length === 0 ? (
              <Typography.Text type="secondary">在上方表格勾选（至少 2 只）</Typography.Text>
            ) : (
              selectedCodes.map((c) => {
                const r = recs.find((x) => x.stock_code === c)
                return <Tag key={c}>{r ? r.stock_name : c}</Tag>
              })
            )}
          </span>
        )}
        <Button type="primary" icon={<CalculatorOutlined />} loading={isPending} disabled={!canRun} onClick={run}>
          计算最优配比
        </Button>
      </Space>

      {hasRun && isIdle ? (
        <Alert type="info" showIcon message="组合参数已更改，请重新计算最优配比。" />
      ) : !result ? (
        <Empty
          image={Empty.PRESENTED_IMAGE_SIMPLE}
          description={
            autoPick
              ? '输入总预算后点击计算，系统会在可负担的子集中找夏普最高的组合'
              : '先勾选想买的股票（资金有限可只挑便宜的几只），输入总预算后计算'
          }
        />
      ) : (
        <OptimizerResult result={result} />
      )}
    </Card>
  )
}

function OptimizerResult({ result }: { result: OptimizeResult }) {
  const { mode } = useTheme()
  const assets = result.assets ?? []

  const pieOption = useMemo(
    () => ({
      backgroundColor: 'transparent',
      tooltip: {
        trigger: 'item' as const,
        formatter: (p: { name: string; value: number; percent: number }) =>
          `${p.name}<br/>${fmtMoney(p.value)}（占已分配金额 ${p.percent}%）`,
        backgroundColor: mode === 'dark' ? 'rgba(20,20,28,0.9)' : 'rgba(255,255,255,0.95)',
        borderWidth: 0,
        textStyle: { color: mode === 'dark' ? '#e5e7eb' : '#1c2433' },
      },
      series: [
        {
          type: 'pie' as const,
          radius: ['45%', '75%'],
          center: ['50%', '50%'],
          itemStyle: { borderRadius: 6, borderColor: mode === 'dark' ? '#08080d' : '#f4f6fb', borderWidth: 2 },
          label: { show: false },
          emphasis: { label: { show: false } },
          data: assets.filter((a) => a.amount > 0).map((a, i) => ({
            name: `${a.name} ${a.code}`,
            value: a.amount,
            itemStyle: { color: PIE_COLORS[i % PIE_COLORS.length] },
          })),
        },
      ],
    }),
    [assets, mode],
  )

  const columns: ColumnsType<PortfolioAsset> = [
    {
      title: '代码',
      dataIndex: 'code',
      width: 100,
      render: (code: string) => <Link to={`/stocks/${code}`}>{code}</Link>,
    },
    { title: '名称', dataIndex: 'name', width: 110 },
    {
      title: '优化权重',
      dataIndex: 'weight',
      width: 150,
      sorter: (a, b) => a.weight - b.weight,
      defaultSortOrder: 'descend',
      render: (v: number) => <Progress percent={Math.round(v * 100)} size="small" strokeColor="var(--primary)" style={{ width: 90, marginBottom: 0 }} />,
    },
    {
      title: '现价',
      dataIndex: 'price',
      width: 90,
      align: 'right',
      render: (v: number) => fmtPrice(v),
    },
    {
      title: '建议买入',
      dataIndex: 'shares',
      width: 110,
      align: 'right',
      render: (v: number, r) =>
        v > 0 ? (
          <span>
            {v / 100} 手 <Typography.Text type="secondary" style={{ fontSize: 12 }}>({v} 股)</Typography.Text>
          </span>
        ) : (
          <Typography.Text type="warning" style={{ fontSize: 12 }}>
            预算不足一手（{fmtPrice(r.price)}×100）
          </Typography.Text>
        ),
    },
    {
      title: '金额',
      dataIndex: 'amount',
      width: 110,
      align: 'right',
      render: (v: number) => (v > 0 ? fmtMoney(v) : '—'),
    },
    {
      title: '实际权重',
      dataIndex: 'actual_weight',
      width: 95,
      align: 'right',
      render: (v: number) => (v > 0 ? `${(v * 100).toFixed(1)}%` : '—'),
    },
    {
      title: '预期周收益',
      dataIndex: 'exp_ret_week',
      width: 100,
      align: 'right',
      render: (v: number) => (
        <span style={{ fontSize: 12 }}>{(v * 100).toFixed(2)}%</span>
      ),
    },
  ]

  return (
    <div>
      <Row gutter={16} style={{ marginBottom: 8 }}>
        <Col xs={24} md={10} style={{ minHeight: 240 }}>
          {pieOption.series[0].data.length > 0 ? (
            <ReactECharts option={pieOption} notMerge style={{ height: 240 }} />
          ) : (
            <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="当前预算未分配" />
          )}
        </Col>
        <Col xs={24} md={14}>
          <Row gutter={16}>
            <Col xs={12}>
              <Statistic
                title="组合夏普（年化）"
                value={result.sharpe.toFixed(2)}
                suffix={<Typography.Text type="secondary" style={{ fontSize: 12 }}> 等权 {result.equal_weight_sharpe.toFixed(2)}</Typography.Text>}
              />
            </Col>
            <Col xs={12}>
              <Statistic title="预期年化收益" value={`${(result.exp_ret_annual * 100).toFixed(1)}%`} />
            </Col>
            <Col xs={12}>
              <Statistic title="年化波动" value={`${(result.vol_annual * 100).toFixed(1)}%`} />
            </Col>
            <Col xs={12}>
              <Statistic title="剩余现金" value={fmtMoney(result.cash_left)} valueStyle={{ fontSize: 22 }} />
            </Col>
          </Row>
          <Alert
            style={{ marginTop: 12 }}
            type="info"
            showIcon
            message={`基于过去 ${result.weeks_used} 周历史收益的收缩估计，存在不确定性，仅供参考`}
            description={
              result.subsets_evaluated > 0
                ? `自动模式共评估 ${result.subsets_evaluated} 个预算内可行子集，以上为夏普最高者。子集选择对历史噪声敏感，请结合基本面判断。`
                : undefined
            }
          />
        </Col>
      </Row>
      <Table<PortfolioAsset>
        rowKey="code"
        columns={columns}
        dataSource={assets}
        pagination={false}
        size="small"
      />
    </div>
  )
}
