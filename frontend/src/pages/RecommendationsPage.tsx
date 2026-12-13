import { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Card, Col, Drawer, Empty, Progress, Row, Select, Space, Statistic, Table, Tag, Typography } from 'antd'
import { DownloadOutlined, ReloadOutlined } from '@ant-design/icons'
import { useQuery } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import { Link, useOutletContext, useSearchParams } from 'react-router-dom'
import type { DataStatus } from '../api/setup'
import {
  fetchPerformance,
  fetchRecommendations,
} from '../api/client'
import RiskNote from '../components/RiskNote'
import { basicsProgressText, isPickStrategy, useStrategies } from '../api/strategies'
import { FACTOR_LABELS, type Recommendation, type StrategyInfo } from '../api/types'
import { exportRecommendationsCSV, type FactorColumn } from '../utils/csv'
import { fmtMetric, fmtPct, fmtPrice, pctColor } from '../utils/format'
import PortfolioOptimizer from '../components/PortfolioOptimizer'

const LAST_STRATEGY_KEY = 'stocker-last-strategy'

const REBALANCE_LABEL: Record<string, string> = {
  weekly: '每周调仓',
  monthly: '每月调仓（月末选股）',
  daily: '每日',
}

// 把一条推荐的 factors 数组转成 {key: value}，取不到返回 undefined
function factorMap(r: Recommendation): Record<string, number> {
  const m: Record<string, number> = {}
  for (const f of r.factors ?? []) m[f.name] = f.score
  return m
}

export default function RecommendationsPage() {
  // 从初始化结果进入时直接打开那次生成的名单，不覆盖用户通常在首页选的策略。
  const [params, setParams] = useSearchParams()
  const fromSetup = params.get('from') === 'initialization'
  const setupWeek = params.get('week') || ''
  const [week, setWeek] = useState<string | undefined>(
    fromSetup && /^\d{4}-W\d{2}$/.test(setupWeek) ? setupWeek : undefined,
  )
  const [strategy, setStrategy] = useState<string>(
    () => fromSetup ? 'multi_factor' : localStorage.getItem(LAST_STRATEGY_KEY) || 'multi_factor',
  )
  const [drawerStock, setDrawerStock] = useState<Recommendation | null>(null)
  const [selectedCodes, setSelectedCodes] = useState<string[]>([])

  const strategies = useStrategies()
  const setup = useOutletContext<DataStatus | undefined>()
  const needsToken = setup?.token_source === 'none'
  // 当前策略的定义；注册表还没返回、或本地库里没有这个策略时为 undefined（按多因子口径展示）
  const def: StrategyInfo | undefined = strategies.byCode(strategy)
  const isPick = isPickStrategy(def)
  const primary = def?.metrics?.find((m) => m.key === def.primary)

  const recQuery = useQuery({
    queryKey: ['recommendations', week, strategy],
    queryFn: () => fetchRecommendations(week, strategy),
  })
  // 历史周胜率按策略统计（不同策略的推荐各自独立）
  const perfQuery = useQuery({ queryKey: ['performance', strategy], queryFn: () => fetchPerformance(strategy) })

  const recs = useMemo(() => recQuery.data?.recommendations ?? [], [recQuery.data])
  const currentWeek = recQuery.data?.week ?? week ?? '—'
  const weeks = perfQuery.data?.weeks ?? []

  // 切策略/周次后勾选失效（不同策略的推荐池不同）
  useEffect(() => {
    setSelectedCodes([])
  }, [strategy, week])

  // 本期统计
  const tracked = recs.filter((r) => r.tracked)
  const avgRet = tracked.length
    ? tracked.reduce((s, r) => s + (r.ret_to_date ?? 0), 0) / tracked.length
    : NaN
  const winRate = weeks.some((w) => w.tracked > 0) ? (perfQuery.data?.overall_win_rate_week ?? 0) : undefined

  const metricOf = (r: Recommendation, key?: string) => (key ? factorMap(r)[key] : undefined)

  const columns: ColumnsType<Recommendation> = [
    {
      title: '代码',
      dataIndex: 'stock_code',
      width: 100,
      render: (code: string) => <Link to={`/stocks/${code}`}>{code}</Link>,
    },
    { title: '名称', dataIndex: 'stock_name', width: 110 },
    {
      title: '行业',
      dataIndex: 'industry',
      width: 120,
      ellipsis: true,
      responsive: ['lg'],
    },
    isPick
      ? {
          // 社区选股 / 红利策略：排序依据是原始指标，列表直接展示主指标
          title: primary?.label ?? '排名',
          dataIndex: 'score',
          width: 140,
          sorter: (a, b) => (metricOf(a, 'rank') ?? 99) - (metricOf(b, 'rank') ?? 99),
          defaultSortOrder: 'ascend' as const,
          render: (_: number, r) => {
            const v = metricOf(r, def?.primary)
            return (
              <span>
                <Typography.Text type="secondary" style={{ fontSize: 12, marginRight: 6 }}>
                  第 {metricOf(r, 'rank') ?? '—'} 名
                </Typography.Text>
                {fmtMetric(v, primary?.unit)}
              </span>
            )
          },
        }
      : {
          title: def?.category === 'ml' ? '上涨概率' : '综合分',
          dataIndex: 'score',
          width: 140,
          sorter: (a, b) => a.score - b.score,
          defaultSortOrder: 'descend' as const,
          render: (v: number) => (
            <Progress
              percent={Math.round(v * 100)}
              size="small"
              showInfo={false}
              strokeColor='var(--primary)'
              style={{ width: 80, marginBottom: 0 }}
            />
          ),
        },
    {
      title: '推荐价',
      dataIndex: 'price_at_rec',
      width: 90,
      align: 'right',
      render: (v: number) => fmtPrice(v),
    },
    {
      title: '近 1 周',
      dataIndex: 'ret_week',
      width: 95,
      align: 'right',
      render: (v: number, r) => (r.tracked ? <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> : '—'),
    },
    {
      title: '近 1 月',
      dataIndex: 'ret_month',
      width: 95,
      align: 'right',
      render: (v: number, r) => (r.tracked ? <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> : '—'),
    },
    {
      title: '至今',
      dataIndex: 'ret_to_date',
      width: 95,
      align: 'right',
      render: (v: number, r) => (r.tracked ? <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> : '—'),
    },
    {
      title: '指标',
      width: 70,
      render: (_, r) => (
        <Button type="link" size="small" onClick={() => setDrawerStock(r)}>
          明细
        </Button>
      ),
    },
  ]

  const factorCols: FactorColumn[] =
    isPick && def?.metrics ? def.metrics.map((m) => ({ key: m.key, label: m.label })) : []

  return (
    <Row gutter={[16, 16]}>
      <Col span={24}>
        <Card>
          <Space wrap size="middle" style={{ marginBottom: 12 }}>
            <span>策略：</span>
            <Select<string>
              value={strategy}
              onChange={(next) => {
                if (fromSetup) setParams({}, { replace: true })
                localStorage.setItem(LAST_STRATEGY_KEY, next)
                setStrategy(next)
                setWeek(undefined)
              }}
              showSearch
              optionFilterProp="label"
              style={{ minWidth: 220 }}
              options={strategies.stockGroups.map((g) => ({
                label: g.label,
                options: g.items.map((s) => ({ value: s.code, label: s.name })),
              }))}
              notFoundContent="注册表未加载"
            />
            {def && (
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                <Tag bordered={false}>{REBALANCE_LABEL[def.rebalance] ?? def.rebalance}</Tag>
                {def.rule}
                {def.source ? `（来源：${def.source}）` : ''}
              </Typography.Text>
            )}
          </Space>
          <RiskNote risk={def?.risk} />
          {/* 依赖每日指标的策略：数据没到位、或历史决策日还没补齐时说明进度（补齐后不再打扰） */}
          {def?.needs_basics && (!def.basics_ready || (strategies.basics?.candidates ?? 0) > (strategies.basics?.have ?? 0)) && (
            <Alert
              type={def.basics_ready ? 'info' : 'warning'}
              showIcon
              style={{ marginBottom: 12 }}
              message={
                def.basics_ready
                  ? `每日指标：最新截面 ${strategies.basics?.latest || '—'}，历史决策日已补 ${
                      strategies.basics?.have ?? 0
                    } / ${strategies.basics?.candidates ?? 0} 期`
                  : '该策略依赖每日指标（股息率 / 市值），库里还没有这份数据'
              }
              description={<>{basicsProgressText(strategies.basics, def.basics_ready, !needsToken)}{' '}
                <Link to={needsToken ? '/status?setup=tushare' : '/status'}>{needsToken ? '配置 Tushare' : '查看运行状态'}</Link></>}
            />
          )}
          <Row gutter={16}>
            <Col xs={12} md={6}>
              <Space direction="vertical" size={2}>
                <Typography.Text type="secondary">推荐周期</Typography.Text>
                {recs.length > 0 ? (
                  <>
                    <Typography.Text>{recQuery.data?.decision_date ? `${recQuery.data.decision_date} 收盘选股` : '选股日期暂无记录'}</Typography.Text>
                    <Typography.Text>{recQuery.data?.buy_date ? `${recQuery.data.buy_date} 开盘为买入基准` : '买入基准日待交易日历确认'}</Typography.Text>
                  </>
                ) : <Typography.Text>—</Typography.Text>}
              </Space>
            </Col>
            <Col xs={12} md={6}>
              <Statistic title="推荐数量" value={recs.length} />
            </Col>
            <Col xs={12} md={6}>
              <Statistic
                title="本期平均收益（至今）"
                value={Number.isNaN(avgRet) ? '—' : fmtPct(avgRet)}
                valueStyle={{ color: Number.isNaN(avgRet) ? undefined : pctColor(avgRet) }}
              />
            </Col>
            <Col xs={12} md={6}>
              <Statistic
                title="历史周胜率"
                value={winRate === undefined ? '—' : `${(winRate * 100).toFixed(1)}%`}
              />
            </Col>
          </Row>
        </Card>
      </Col>

      <Col span={24}>
        <Card
          title={
            <Space>
              <span>推荐列表</span>
              <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 400 }}>
                {strategies.nameOf(strategy)}
              </Typography.Text>
            </Space>
          }
          extra={
            <Space>
              <Typography.Text type="secondary">
                {weeks.length > 0 ? '周次：' : ''}
              </Typography.Text>
              {weeks.slice(0, 8).map((w) => (
                <Tag.CheckableTag
                  key={w.week}
                  checked={(week ?? currentWeek) === w.week}
                  onChange={() => {
                    if (fromSetup) setParams({ from: 'initialization', ...(week === w.week ? {} : { week: w.week }) }, { replace: true })
                    setWeek(w.week === week && week ? undefined : w.week)
                  }}
                >
                  {w.week}
                </Tag.CheckableTag>
              ))}
              <Button
                size="small"
                icon={<ReloadOutlined />}
                onClick={() => Promise.all([recQuery.refetch(), perfQuery.refetch()])}
                loading={recQuery.isFetching || perfQuery.isFetching}
              >
                刷新
              </Button>
              <Button
                size="small"
                type="primary"
                ghost
                icon={<DownloadOutlined />}
                disabled={recs.length === 0}
                onClick={() =>
                  exportRecommendationsCSV(currentWeek, recs, factorCols, isPick ? '排名' : undefined, isPick)
                }
              >
                导出 CSV
              </Button>
            </Space>
          }
        >
          {(recQuery.isError || perfQuery.isError) && (
            <Alert
              type="warning"
              showIcon
              message={`${[recQuery.isError && '推荐名单', perfQuery.isError && '周次与历史胜率'].filter(Boolean).join('、')}未能更新，请重试刷新`}
            />
          )}
          <Table<Recommendation>
            rowKey="stock_code"
            columns={columns}
            dataSource={recs}
            loading={recQuery.isLoading}
            rowSelection={{
              selectedRowKeys: selectedCodes,
              onChange: (keys) => setSelectedCodes(keys as string[]),
            }}
            locale={{
              emptyText: (
                <Empty
                  description={
                    setup && !setup.bars_date
                      ? <>还没有股票日线，请先在<Link to="/status">运行状态</Link>初始化数据。</>
                      : def?.needs_basics && !def.basics_ready
                      ? '该策略需要每日指标，请查看上方说明。'
                      : def?.rebalance === 'monthly'
                        ? '该策略按月调仓，只在每月最后一个交易日生成。可到「运行状态」页点击「运行策略」生成当期'
                        : '暂无推荐。本周最后一个交易日的收盘行情到齐后，可在「运行状态」页运行策略'
                  }
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                />
              ),
            }}
            pagination={false}
            size="middle"
          />
        </Card>
      </Col>

      <Col span={24}>
        <PortfolioOptimizer recs={recs} selectedCodes={selectedCodes} />
      </Col>

      <Drawer
        title={drawerStock ? `${drawerStock.stock_name}（${drawerStock.stock_code}）${isPick ? '指标明细' : '因子明细'}` : ''}
        placement="right"
        width={360}
        open={!!drawerStock}
        onClose={() => setDrawerStock(null)}
      >
        {drawerStock && isPick ? (
          <Space direction="vertical" style={{ width: '100%' }} size="middle">
            {(def?.metrics ?? []).map((m) => (
              <div key={m.key} style={{ display: 'flex', justifyContent: 'space-between' }}>
                <Typography.Text type="secondary">{m.label}</Typography.Text>
                <Typography.Text strong>{fmtMetric(factorMap(drawerStock)[m.key], m.unit)}</Typography.Text>
              </div>
            ))}
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              指标按决策日可知数据计算（财务按公告日对齐），排序规则见策略说明。
              {def?.risk ? ` 风险提示：${def.risk}` : ''}
            </Typography.Text>
          </Space>
        ) : (
          drawerStock && (
            <Space direction="vertical" style={{ width: '100%' }} size="middle">
              {(drawerStock.factors ?? []).map((f) => (
                <div key={f.name}>
                  <Typography.Text type="secondary">{FACTOR_LABELS[f.name] ?? f.name}</Typography.Text>
                  <Progress
                    percent={Math.round(f.score * 100)}
                    strokeColor={f.score >= 0.7 ? 'var(--primary)' : 'var(--glass-bg-strong)'}
                    format={(p) => `${p}`}
                  />
                </div>
              ))}
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                分值为该股在行业内该因子的分位（0~100），越高越好。合成权重见策略配置。
              </Typography.Text>
            </Space>
          )
        )}
      </Drawer>
    </Row>
  )
}
