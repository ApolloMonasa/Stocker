import { useEffect, useMemo, useState } from 'react'
import { Alert, App, Button, Card, Col, Drawer, Empty, Progress, Row, Select, Space, Statistic, Table, Tag, Typography } from 'antd'
import { DownloadOutlined, ReloadOutlined } from '@ant-design/icons'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import { Link, useOutletContext, useSearchParams } from 'react-router-dom'
import { actionError, type DataStatus } from '../api/setup'
import {
  fetchPerformance,
  fetchRecommendations,
  triggerRunStrategy,
} from '../api/client'
import RiskNote from '../components/RiskNote'
import { basicsProgressText, isPickStrategy, useStrategies } from '../api/strategies'
import { FACTOR_LABELS, type Recommendation, type StrategyInfo } from '../api/types'
import { exportRecommendationsCSV, type FactorColumn } from '../utils/csv'
import { fmtMetric, fmtPct, fmtPrice, pctColor } from '../utils/format'
import PortfolioOptimizer from '../components/PortfolioOptimizer'

const LAST_STRATEGY_KEY = 'stocker-last-strategy'

const WEEK_LABEL = {
  current: '本周',
  previous: '本周暂无名单，已显示上周',
  older: '本周和上周暂无名单，已显示历史记录',
}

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
  const { message } = App.useApp()
  const queryClient = useQueryClient()
  // 从初始化结果进入时直接打开那次生成的名单，不覆盖用户通常在首页选的策略。
  const [params, setParams] = useSearchParams()
  const fromSetup = params.get('from') === 'initialization'
  const requestedWeek = params.get('week') || ''
  const week = /^\d{4}-W\d{2}$/.test(requestedWeek) ? requestedWeek : undefined
  const [strategy, setStrategy] = useState<string>(() =>
    fromSetup ? 'multi_factor' : (week && params.get('strategy')) || localStorage.getItem(LAST_STRATEGY_KEY) || 'multi_factor',
  )
  // 固定策略和周次。即使其他标签页切换过策略，看完个股后返回也能看到原名单。
  const setWeek = (next?: string) => {
    const search = new URLSearchParams(params)
    if (next) {
      search.set('week', next)
      if (!fromSetup) search.set('strategy', strategy)
    } else {
      search.delete('week')
      search.delete('strategy')
    }
    setParams(search, { replace: true })
  }
  const [drawerStock, setDrawerStock] = useState<Recommendation | null>(null)
  const [selectedCodes, setSelectedCodes] = useState<string[]>([])

  const strategies = useStrategies()
  const setup = useOutletContext<DataStatus | undefined>()
  const needsToken = setup?.token_source === 'none'
  // 刷新历史周次时名单可能先返回。策略定义到齐前只显示通用列，避免误用多因子口径。
  const def: StrategyInfo | undefined = strategies.byCode(strategy)
  const missingStrategy = !def && !strategies.isFetching
  const isPick = isPickStrategy(def)
  const primary = def?.metrics?.find((m) => m.key === def.primary)

  const recQuery = useQuery({
    queryKey: ['recommendations', week, strategy],
    queryFn: () => fetchRecommendations(week, strategy),
    refetchInterval: week ? false : 60_000,
  })
  // 历史周胜率按策略统计（不同策略的推荐各自独立）
  const perfQuery = useQuery({
    queryKey: ['performance', strategy],
    queryFn: () => fetchPerformance(strategy),
    refetchInterval: week ? false : 60_000,
  })

  const recs = useMemo(() => recQuery.data?.recommendations ?? [], [recQuery.data])
  const currentWeek = recQuery.data?.week ?? week ?? '—'
  const weeks = perfQuery.data?.weeks ?? []
  const relation = recQuery.data?.week_relation
  const canRun = !week && def?.rebalance === 'weekly' && relation !== 'current' && setup?.bars_date &&
    (!def.needs_basics || def.basics_ready) && recQuery.isSuccess
  const run = useMutation({
    mutationFn: (code: string) => triggerRunStrategy(code),
    onSuccess: async (result, code) => {
      if (result.recommended) {
        const detail = result.message || `${result.week} 推荐 ${result.recommended} 只`
        message.success(`${strategies.nameOf(code)} · ${detail}`)
      }
      await Promise.all(['recommendations', 'performance', 'strategies', 'runs'].map(
        key => queryClient.invalidateQueries({ queryKey: [key] }),
      ))
    },
    onError: (error) => { message.error(actionError(error)) },
  })
  const pendingReason = canRun && run.isSuccess && run.variables === strategy && !run.data.recommended
    ? run.data.message || '本期暂无符合条件的股票。'
    : ''

  function emptyDescription() {
    if (recQuery.isLoading) return '正在读取推荐…'
    if (recQuery.isError) return '暂时无法读取推荐，请重试刷新。'
    if (week) return `${week} 没有正式推荐，请切换历史周次或回到最新。`
    if (setup && !setup.bars_date) return <>还没有股票日线，请先在<Link to="/status">运行状态</Link>初始化数据。</>
    if (def?.needs_basics && !def.basics_ready) return '该策略需要每日指标，请查看上方说明。'
    if (def?.rebalance === 'monthly') return <>月度策略在每月最后一个交易日收盘后选股，可前往<Link to="/status">运行状态</Link>运行策略。</>
    if (pendingReason) return '暂无推荐。'
    return '暂无推荐。点击「运行策略」，本周收盘行情未到齐时会尝试补算上周的名单。'
  }

  // 切策略/周次后勾选失效（不同策略的推荐池不同）
  useEffect(() => {
    setSelectedCodes([])
    setDrawerStock(null)
  }, [strategy, week, currentWeek])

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
          hidden: !def,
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
        <Button type="link" size="small" disabled={!def} onClick={() => setDrawerStock(r)}>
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
              aria-label="选股策略"
              value={strategy}
              onChange={(next) => {
                if (fromSetup || week) setParams({}, { replace: true })
                localStorage.setItem(LAST_STRATEGY_KEY, next)
                setStrategy(next)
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
          <Space wrap style={{ display: 'flex', marginBottom: 12 }}>
            <label htmlFor="recommendation-week">历史周次</label>
            <Select<string>
              id="recommendation-week"
              value={week ?? 'latest'}
              showSearch
              optionFilterProp="label"
              style={{ width: 250 }}
              loading={perfQuery.isFetching}
              onChange={(value) => setWeek(value === 'latest' ? undefined : value)}
              options={[
                { value: 'latest', label: '自动跟随最新一期' },
                ...weeks.map(w => ({
                  value: w.week,
                  label: w.decision_date ? `${w.week} · ${w.decision_date} 收盘` : w.week,
                })),
              ]}
              notFoundContent="没有匹配的历史名单"
            />
            {week ? (
              <Button type="link" size="small" onClick={() => setWeek()}>回到最新</Button>
            ) : recs.length > 0 && (
              <Typography.Text type="secondary">
                {relation ? WEEK_LABEL[relation] : '最新一期'} {currentWeek}
              </Typography.Text>
            )}
            {canRun && (
              <Button type="primary" ghost loading={run.isPending} disabled={setup.syncing}
                onClick={() => run.mutate(strategy)}>运行策略</Button>
            )}
          </Space>
          {pendingReason && (
            <Alert type="info" showIcon style={{ marginBottom: 12 }}
              message={<>{pendingReason} <Link to="/status">查看运行状态</Link></>} />
          )}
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
          <Row gutter={[16, 12]}>
            <Col xs={24} sm={12} lg={6}>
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
            <Col xs={12} lg={6}>
              <Statistic title="推荐数量" value={recs.length} />
            </Col>
            <Col xs={12} lg={6}>
              <Statistic
                title="本期平均收益（至今）"
                value={Number.isNaN(avgRet) ? '—' : fmtPct(avgRet)}
                valueStyle={{ color: Number.isNaN(avgRet) ? undefined : pctColor(avgRet) }}
              />
            </Col>
            <Col xs={12} lg={6}>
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
            <Space wrap>
              <span>推荐列表</span>
              <Typography.Text type="secondary" style={{ fontSize: 12, fontWeight: 400 }}>
                {strategies.nameOf(strategy)}
              </Typography.Text>
            </Space>
          }
          extra={
            <Space>
              <Button
                size="small"
                icon={<ReloadOutlined />}
                onClick={() => Promise.all([recQuery.refetch(), perfQuery.refetch(), !def && strategies.refetch()])}
                loading={recQuery.isFetching || perfQuery.isFetching || (!def && strategies.isFetching)}
              >
                刷新
              </Button>
              <Button
                size="small"
                type="primary"
                ghost
                icon={<DownloadOutlined />}
                disabled={!def || recs.length === 0}
                loading={!def && strategies.isFetching && recs.length > 0}
                onClick={() =>
                  exportRecommendationsCSV(currentWeek, recs, factorCols, isPick ? '排名' : undefined, isPick)
                }
              >
                导出 CSV
              </Button>
            </Space>
          }
        >
          {(recQuery.isError || perfQuery.isError || missingStrategy) && (
            <Alert
              type="warning"
              showIcon
              message={`${[recQuery.isError && '推荐名单', perfQuery.isError && '周次与历史胜率', missingStrategy && '策略指标'].filter(Boolean).join('、')}未能更新，请重试刷新`}
            />
          )}
          <Table<Recommendation>
            rowKey="stock_code"
            scroll={{ x: 950 }}
            columns={columns}
            dataSource={recs}
            loading={recQuery.isLoading}
            rowSelection={{
              selectedRowKeys: selectedCodes,
              onChange: (keys) => setSelectedCodes(keys as string[]),
            }}
            locale={{
              emptyText: <Empty description={emptyDescription()} image={Empty.PRESENTED_IMAGE_SIMPLE} />,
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
