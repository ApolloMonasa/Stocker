import { useState } from 'react'
import { Alert, Button, Card, Col, DatePicker, Divider, InputNumber, Row, Select, Space, Statistic, Tag, Typography } from 'antd'
import { PlayCircleOutlined } from '@ant-design/icons'
import dayjs, { type Dayjs } from 'dayjs'
import { useMutation } from '@tanstack/react-query'
import { Link, useOutletContext } from 'react-router-dom'
import type { DataStatus } from '../api/setup'
import { fetchBacktest } from '../api/client'
import { benchmarkName, useStrategies } from '../api/strategies'
import { fmtPct, pctColor } from '../utils/format'
import NavChart from '../components/NavChart'
import RiskNote from '../components/RiskNote'

// 回测：选股类（周度 / 月度调仓，次日开盘成交）与 ETF 策略（日频信号）共用同一组统计口径
export default function BacktestPage() {
  const strategies = useStrategies()
  const setup = useOutletContext<DataStatus | undefined>()
  const [start, setStart] = useState<Dayjs | null>(dayjs().subtract(3, 'year'))
  const [end, setEnd] = useState<Dayjs | null>(null)
  const [topN, setTopN] = useState<number | null>(10)
  const [strategy, setStrategy] = useState('multi_factor')
  const [hasRun, setHasRun] = useState(false)

  const def = strategies.byCode(strategy)
  const isEtf = def?.kind === 'etf' || strategy.startsWith('etf_')

  const benchmark = benchmarkName(def)

  const backtest = useMutation({ mutationFn: fetchBacktest })
  const report = backtest.data
  const needsRerun = hasRun && backtest.isIdle

  function runBacktest() {
    const params: Record<string, string> = { strategy }
    if (start) params.start_date = start.format('YYYY-MM-DD')
    if (end) params.end_date = end.format('YYYY-MM-DD')
    if (topN && !isEtf) params.top_n = String(topN)
    setHasRun(true)
    backtest.mutate(params)
  }

  // 下拉选项：选股类按类别分组，ETF 类单独一组
  const options = [
    ...strategies.stockGroups.map((g) => ({
      label: g.label,
      options: g.items.map((s) => ({ value: s.code, label: s.name })),
    })),
    ...(strategies.etf.length > 0
      ? [{ label: 'ETF 择时 / 轮动 / 配置', options: strategies.etf.map((s) => ({ value: s.code, label: s.name })) }]
      : []),
  ]

  return (
    <Row gutter={[16, 16]}>
      <Col span={24}>
        <Card>
          <Space wrap size="middle">
            <span>策略：</span>
            <Select<string>
              value={strategy}
              onChange={(value) => {
                setStrategy(value)
                backtest.reset()
              }}
              showSearch
              optionFilterProp="label"
              style={{ minWidth: 220 }}
              options={options}
            />
            <span>起始：</span>
            <DatePicker
              value={start}
              onChange={(value) => {
                setStart(value)
                backtest.reset()
              }}
              allowClear={false}
            />
            <span>截止：</span>
            <DatePicker
              value={end}
              onChange={(value) => {
                setEnd(value)
                backtest.reset()
              }}
              placeholder="至今"
            />
            {!isEtf && (
              <>
                <span>持仓数：</span>
                <InputNumber
                  min={5} max={50} value={topN}
                  onChange={(value) => {
                    setTopN(value)
                    backtest.reset()
                  }}
                  style={{ width: 80 }}
                />
              </>
            )}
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
          <div style={{ marginTop: 8 }}>
            {def?.rule && (
              <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 4 }}>
                <Tag bordered={false}>{isEtf ? '日频信号' : def.rebalance === 'monthly' ? '月度调仓' : '周度调仓'}</Tag>
                {def.rule}
              </Typography.Paragraph>
            )}
            <RiskNote risk={def?.risk} />
            {def?.needs_basics && !def.basics_ready && (
              <Alert type="warning" showIcon style={{ marginBottom: 8 }} message={
                setup?.token_source === 'none'
                  ? <>本策略需要股息率或市值数据。请先<Link to="/status?setup=tushare">配置 Tushare</Link> 并同步每日指标。</>
                  : <>还没有每日指标。请到<Link to="/status">运行状态</Link> 查看同步进度和接口权限。</>
              } />
            )}
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {def?.category === 'grid'
                ? '网格策略按区间首日开盘价建仓，基准按同一开盘价买入并持有该 ETF。'
                : isEtf
                ? 'ETF 策略：收盘出信号、次日开盘成交（目标里有 ETF 停牌或开盘封板的，整次换仓顺延到下一交易日），空仓收益记 0，单边费率 5bps；净值从区间首个交易日的收盘起算'
                : '选股策略：决策日收盘选股、下一交易日开盘调仓，单边费率 5bps（只按实际成交的金额算）。logreg / gbdt 为 walk-forward 回测（每 13 周重训），耗时数分钟'}
            </Typography.Text>
            {!isEtf && (
              <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block' }}>
                撮合：调仓时名单里没变的持仓不交易，只卖出落选的、用现金等权买入新进名单的；开盘涨停的买不进（放弃，资金空置到下次调仓），
                停牌或开盘跌停的卖不出（之后每个交易日开盘再试）。
              </Typography.Text>
            )}
          </div>
        </Card>
      </Col>

      {backtest.error && (
        <Col span={24}>
          <Alert type="error" showIcon message={backtestError(backtest.error)} />
        </Col>
      )}

      {report && !report.ok && (
        <Col span={24}>
          <Alert type="warning" showIcon message={report.message || '回测失败'} />
        </Col>
      )}

      {needsRerun ? (
        <Col span={24}>
          <Alert type="info" showIcon message="参数已更改，请重新运行回测。" />
        </Col>
      ) : (
        <>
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
                    title={`同期${benchmark}`}
                    value={report?.ok ? fmtPct(report.benchmark_return) : '—'}
                    valueStyle={{ color: report?.ok ? pctColor(report.benchmark_return) : undefined }}
                  />
                </Col>
                <Col xs={12} md={4}>
                  <Statistic title={`超额收益（相对${benchmark}）`} value={report?.ok ? fmtPct(report.total_return - report.benchmark_return) : '—'} />
                </Col>
                <Col xs={12} md={4}>
                  <Statistic
                    title="年化夏普"
                    value={report?.ok && Number.isFinite(report.sharpe) ? report.sharpe.toFixed(2) : '—'}
                  />
                </Col>
              </Row>
              {report?.ok && report.random_returns && report.random_returns.length > 0 && (
                <>
                  <Divider style={{ margin: '16px 0 12px' }} />
                  <Space wrap size="large" align="start">
                    <Statistic
                      title={`换一批股票（${report.random_returns.length} 次随机）`}
                      value={`${fmtPct(report.random_returns[0])} ~ ${fmtPct(report.random_returns[report.random_returns.length - 1])}`}
                    />
                    <Statistic title="随机中位数" value={fmtPct(report.random_returns[Math.floor(report.random_returns.length / 2)])} />
                    <Typography.Text type="secondary" style={{ fontSize: 12, maxWidth: 560, display: 'inline-block', paddingTop: 4 }}>
                      {randomVerdict(report.total_return, report.random_returns)}
                    </Typography.Text>
                  </Space>
                  <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 4 }}>
                    对照口径：每个决策日从满足策略条件、进入排序的股票里随机抽取同样只数
                    {report.random_candidates ? `（候选平均 ${report.random_candidates} 只）` : ''}，等权买入、同一套撮合与费率，重复 30 次。
                  </Typography.Text>
                </>
              )}
              {report?.ok && !isEtf && (
                <Typography.Text type="secondary" style={{ fontSize: 12, display: 'block', marginTop: 8 }}>
                  {matchNote(report.blocked_buys ?? 0, report.deferred_sells ?? 0)}
                </Typography.Text>
              )}
            </Card>
          </Col>

          <Col span={24}>
            <Card title={`净值曲线（对照：${benchmark}）`}>
              <NavChart
                curve={report?.equity_curve}
                strategyName={strategies.nameOf(strategy)}
                benchmarkName={benchmark}
                emptyText={report?.ok === false ? '无法生成曲线' : '选择策略后点击「运行回测」'}
              />
            </Card>
          </Col>
        </>
      )}
    </Row>
  )
}

// backtestError 请求本身失败时的提示（接口 4xx / 5xx、超时）。以前这种失败在页面上没有任何提示，
// 点了「运行回测」只是转一会儿然后没反应——梯度提升树的五年窗口超过网关的 10 分钟上限时就是这样。
function backtestError(e: unknown): string {
  const resp = (e as { response?: { data?: { message?: unknown } } })?.response?.data
  if (resp && typeof resp === 'object' && typeof resp.message === 'string' && resp.message) return `回测请求失败：${resp.message}`
  const msg = (e as Error)?.message
  if (msg && /timeout/i.test(msg)) return '回测请求超时：机器学习策略的窗口越长越慢，请缩短区间或换别的策略'
  return `回测请求失败：${msg || '未知错误'}`
}

// matchNote 这段回测里有多少笔没能按开盘价成交。数字都为 0 时只说明口径，不堆零。
function matchNote(blockedBuys: number, deferredSells: number): string {
  const parts: string[] = []
  if (blockedBuys > 0) parts.push(`${blockedBuys} 笔开盘涨停买不进（资金空置到下次调仓）`)
  if (deferredSells > 0) parts.push(`${deferredSells} 笔停牌或开盘跌停没能按期卖出`)
  if (parts.length === 0) return '这段区间里没有买不进或卖不出的情况，所有调仓都按开盘价成交了。'
  return `可成交性：${parts.join('，')}。`
}

// randomVerdict 规则的结果相对随机选股的区间处于什么位置。
// 每个决策日从进入排序的全部候选里随机抽取与实际持仓同样只数、重复 30 次——只筛不排的策略
// （满足条件的有几百只、只买 10 只）单次回测的数字主要反映挑中了哪几只，这个区间把它摆出来。
function randomVerdict(actual: number, random: number[]): string {
  const lo = random[0]
  const hi = random[random.length - 1]
  const a = fmtPct(actual)
  if (actual > hi) return `规则的结果（${a}）高于全部 ${random.length} 次随机选股：选股规则在这段区间里起了作用。`
  if (actual < lo) return `规则的结果（${a}）低于全部 ${random.length} 次随机选股：这段时间按规则选出的股票比随机挑的更差。`
  return `规则的结果（${a}）落在随机区间内：换个挑法结果差不多，这段时间的数字主要反映行情，不能据此判断选股规则有没有用。`
}
