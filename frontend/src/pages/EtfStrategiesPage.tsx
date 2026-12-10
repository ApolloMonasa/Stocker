import { useState } from 'react'
import { Alert, Button, Card, Col, Drawer, Empty, InputNumber, Row, Segmented, Space, Statistic, Table, Tag, Tooltip, Typography } from 'antd'
import dayjs from 'dayjs'
import { useQuery } from '@tanstack/react-query'
import { fetchEtfStrategy, fetchGridPlan } from '../api/client'
import { benchmarkName, useStrategies } from '../api/strategies'
import type { EtfSignal, EtfStrategyDetail, EtfSwitch, GridPlan, StrategyInfo } from '../api/types'
import { fmtAmountWan, fmtPct, fmtPrice, pctColor } from '../utils/format'
import NavChart from '../components/NavChart'

const KIND_LABEL: Record<string, string> = {
  asset: '持有',
  cash: '空仓',
  fallback: '避险',
  weights: '配置',
  grid: '网格',
}

const RANGES = [
  { label: '近 3 月', value: 90 },
  { label: '近 1 年', value: 365 },
  { label: '近 3 年', value: 1095 },
]

// 目标持仓的一句话描述，如「国债ETF 100%」或「沪深300ETF 30% + 十年国债ETF 40% + …」
function signalText(sig?: EtfSignal | null): string {
  if (!sig) return '—'
  if (sig.kind === 'grid') return '按网格计划分档挂单（见详情）'
  if (!sig.assets || sig.assets.length === 0) return '持币，不持仓'
  return sig.assets.map((a) => `${a.name} ${(a.weight * 100).toFixed(0)}%`).join(' + ')
}

// 「每 N 个交易日检查一次」的策略：检查日整体平移 0 ~ N-1 个交易日时各自的区间收益。
// 单个数字取决于检查日从哪天起算（同一区间换个起始日可能差出几十个百分点），所以把区间与平均摆出来，
// 免得只看到一个碰巧最好的数。
function PhaseRange({ returns, label }: { returns?: number[] | null; label: string }) {
  if (!returns || returns.length < 2) return null
  const lo = Math.min(...returns)
  const hi = Math.max(...returns)
  const avg = returns.reduce((a, b) => a + b, 0) / returns.length
  const colored = (v: number) => <Typography.Text style={{ fontSize: 12, color: pctColor(v) }}>{fmtPct(v)}</Typography.Text>
  return (
    <Typography.Paragraph type="secondary" style={{ fontSize: 12, margin: '4px 0 0' }}>
      检查日的起点不同，{label}结果在 {colored(lo)} ~ {colored(hi)} 之间（{returns.length} 个起点平均 {colored(avg)}）；
      上面的数字是本系统检查日历的结果。
    </Typography.Paragraph>
  )
}

// ETF 择时 / 轮动 / 配置 / 网格类策略：每个策略一张卡片展示当前信号与近一年回测，点开看区间净值
export default function EtfStrategiesPage() {
  const strategies = useStrategies()
  const [openCode, setOpenCode] = useState<string | null>(null)
  const [days, setDays] = useState(365)

  const detailQuery = useQuery({
    queryKey: ['etf-strategy', openCode, days],
    queryFn: () => fetchEtfStrategy(openCode ?? '', dayjs().subtract(days, 'day').format('YYYY-MM-DD')),
    enabled: !!openCode,
  })
  const detail = detailQuery.data
  const opened = strategies.byCode(openCode ?? '')

  return (
    <Row gutter={[16, 16]}>
      <Col span={24}>
        <Alert
          type="info"
          showIcon
          message="这些策略只回答一个问题：按规则，今天收盘后应该持有哪只 ETF"
          description="信号在收盘后计算、下一交易日开盘执行（目标里的 ETF 停牌或开盘封板时，整次换仓顺延到下一交易日）；空仓收益记 0。这里只做分析与展示，不代客下单。卡片上的「近一年」为同口径回测，不是未来收益的承诺。"
        />
      </Col>

      {strategies.etf.length === 0 && (
        <Col span={24}>
          <Card>
            <Empty description="没有可用的 ETF 策略（策略注册表未加载，或服务版本过旧）" image={Empty.PRESENTED_IMAGE_SIMPLE} />
          </Card>
        </Col>
      )}

      {strategies.etf.map((s) => (
        <Col xs={24} md={12} xl={8} key={s.code}>
          <Card
            title={
              // 名称可能很长（「三标的轮动（上证50 / 创业板50 / 黄金）」）：可收缩的一行 + 省略号，
              // 否则会硬裁在「详情与回测」按钮下面；分类标签不收缩
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                <Typography.Text ellipsis={{ tooltip: s.name }} style={{ flex: '1 1 auto', minWidth: 0 }}>
                  {s.name}
                </Typography.Text>
                <Tag bordered={false} style={{ flex: 'none', marginInlineEnd: 0 }}>
                  {s.category_label}
                </Tag>
              </div>
            }
            extra={
              <Button type="link" size="small" onClick={() => setOpenCode(s.code)}>
                详情与回测
              </Button>
            }
            styles={{ body: { minHeight: 250 } }}
          >
            <Typography.Paragraph type="secondary" style={{ fontSize: 12, minHeight: 40, marginBottom: 8 }}>
              {s.rule}
            </Typography.Paragraph>

            <div style={{ marginBottom: 4 }}>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                当前信号{s.signal?.date ? `（${s.signal.date} 收盘）` : ''}
              </Typography.Text>
            </div>
            <div style={{ fontSize: 16, fontWeight: 600, marginBottom: 4, minHeight: 24 }}>
              {s.signal ? (
                <>
                  <Tag color={s.signal.kind === 'cash' ? 'default' : s.signal.kind === 'fallback' ? 'gold' : s.category === 'alloc' ? 'geekblue' : 'purple'} bordered={false}>
                    {KIND_LABEL[s.signal.kind] ?? s.signal.kind}
                  </Tag>
                  {signalText(s.signal)}
                </>
              ) : (
                <Typography.Text type="warning">行情缺失</Typography.Text>
              )}
            </div>
            {s.signal?.note && (
              <Tooltip title={s.signal.note}>
                <Typography.Paragraph type="secondary" ellipsis={{ rows: 2 }} style={{ fontSize: 12, marginBottom: 12 }}>
                  {s.signal.note}
                </Typography.Paragraph>
              </Tooltip>
            )}

            <Row gutter={8}>
              <Col span={8}>
                <Statistic
                  title="近一年收益"
                  value={s.backtest_year?.ok ? fmtPct(s.backtest_year.total_return) : '—'}
                  valueStyle={{ fontSize: 18, color: s.backtest_year?.ok ? pctColor(s.backtest_year.total_return) : undefined }}
                />
              </Col>
              <Col span={8}>
                <Statistic title="最大回撤" value={s.backtest_year?.ok ? `-${s.backtest_year.max_drawdown.toFixed(1)}%` : '—'} valueStyle={{ fontSize: 18 }} />
              </Col>
              <Col span={8}>
                <Statistic
                  title={`同期${benchmarkName(s)}`}
                  value={s.backtest_year?.ok ? fmtPct(s.backtest_year.benchmark_return) : '—'}
                  valueStyle={{ fontSize: 18, color: s.backtest_year?.ok ? pctColor(s.backtest_year.benchmark_return) : undefined }}
                />
              </Col>
            </Row>
            <PhaseRange returns={s.backtest_year?.phase_returns} label="近一年" />
            {s.backtest_year && !s.backtest_year.ok && s.backtest_year.message && (
              <Typography.Text type="warning" style={{ fontSize: 12 }}>
                {s.backtest_year.message}
              </Typography.Text>
            )}
          </Card>
        </Col>
      ))}

      <Drawer
        title={opened ? `${opened.name} · 规则与回测` : ''}
        placement="right"
        width={720}
        open={!!openCode}
        onClose={() => setOpenCode(null)}
        destroyOnClose
      >
        {opened && <EtfDetail def={opened} detail={detail} loading={detailQuery.isFetching} days={days} onDays={setDays} />}
      </Drawer>
    </Row>
  )
}

function EtfDetail({
  def,
  detail,
  loading,
  days,
  onDays,
}: {
  def: StrategyInfo
  detail?: EtfStrategyDetail
  loading: boolean
  days: number
  onDays: (d: number) => void
}) {
  const bt = detail?.backtest
  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      <div>
        <Typography.Paragraph style={{ marginBottom: 4 }}>
          <Tag bordered={false}>规则</Tag>
          {def.rule}
        </Typography.Paragraph>
        <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginBottom: 4 }}>
          来源：{def.source}
        </Typography.Paragraph>
        <Alert type="warning" showIcon message="风险提示" description={def.risk} />
      </div>

      {detail?.signal && (
        // 「每 N 个交易日检查一次」的策略在非检查日给出的是沿用的目标，不需要次日执行——执行时点写在信号说明里
        <Card size="small" title={`当前目标（${detail.signal.date} 收盘）`}>
          <Space direction="vertical" size={4}>
            <Typography.Text strong>
              {KIND_LABEL[detail.signal.kind] ?? detail.signal.kind}：{signalText(detail.signal)}
            </Typography.Text>
            <Typography.Text type="secondary">{detail.signal.note}</Typography.Text>
          </Space>
        </Card>
      )}

      <Space wrap>
        <span>回测区间：</span>
        <Segmented options={RANGES} value={days} onChange={onDays} />
      </Space>
      {bt && !bt.ok && <Alert type="warning" showIcon message={bt.message || '回测失败'} />}
      {bt?.ok && (
        <>
          <Row gutter={16}>
            <Col xs={12} md={6}>
              <Statistic title="总收益" value={fmtPct(bt.total_return)} valueStyle={{ color: pctColor(bt.total_return) }} />
            </Col>
            <Col xs={12} md={6}>
              <Statistic title="年化收益" value={fmtPct(bt.annual_return)} valueStyle={{ color: pctColor(bt.annual_return) }} />
            </Col>
            <Col xs={12} md={6}>
              <Statistic title="最大回撤" value={`-${bt.max_drawdown.toFixed(1)}%`} />
            </Col>
            <Col xs={12} md={6}>
              <Statistic
                title={`同期${benchmarkName(def)}`}
                value={fmtPct(bt.benchmark_return)}
                valueStyle={{ color: pctColor(bt.benchmark_return) }}
              />
            </Col>
          </Row>
          <PhaseRange returns={bt.phase_returns} label={RANGES.find((r) => r.value === days)?.label ?? ''} />
          <NavChart curve={bt.equity_curve} strategyName={def.name} benchmarkName={benchmarkName(def)} />
        </>
      )}
      {loading && !bt && <Empty description="回测计算中…" image={Empty.PRESENTED_IMAGE_SIMPLE} />}

      {def.category === 'grid' && <GridPlanPanel code={def.code} />}

      {detail?.switches && detail.switches.length > 0 && (
        <Table<EtfSwitch>
          size="small"
          rowKey="date"
          pagination={{ pageSize: 10, size: 'small' }}
          dataSource={detail.switches}
          columns={[
            { title: '执行日', dataIndex: 'date', width: 110 },
            { title: '目标', dataIndex: 'target', render: (t: EtfSignal) => `${KIND_LABEL[t.kind] ?? t.kind}：${signalText(t)}` },
          ]}
        />
      )}
    </Space>
  )
}

// 网格计划：按预算换算的各档挂单参考（只做展示，用户自行挂单）
function GridPlanPanel({ code }: { code: string }) {
  const [budget, setBudget] = useState(100000)
  const planQuery = useQuery({ queryKey: ['grid-plan', code, budget], queryFn: () => fetchGridPlan(code, budget) })
  const plan: GridPlan | undefined = planQuery.data?.plan
  if (!plan) return null
  const fmtShares = (n: number) => (n > 0 ? `${n} 份（${n / 100} 手）` : '—')
  return (
    <Card size="small" title="网格计划（按预算换算，仅供参考）">
      <Space direction="vertical" size="small" style={{ width: '100%' }}>
        <Space wrap align="center">
          <span>预算：</span>
          <InputNumber
            value={budget}
            min={10000}
            step={10000}
            formatter={(v) => `${(Number(v) ?? 0).toLocaleString('zh-CN')}`}
            parser={(t) => Number((t ?? '').replace(/[^\d]/g, ''))}
            onChange={(v) => setBudget(Number(v) ?? 0)}
            style={{ width: 140 }}
            addonAfter="元"
          />
        </Space>
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          自 {plan.anchor_date} 起回放：档位间距 {(plan.step_pct * 100).toFixed(0)}%，底仓 {(plan.base_pct * 100).toFixed(0)}%，每格约{' '}
          {fmtAmountWan(plan.unit_amount)}；已触发买入 {plan.buys} 格、卖出 {plan.sells} 格
        </Typography.Text>
        <Row gutter={16}>
          <Col xs={12} md={6}>
            <Statistic title="当前仓位" value={`${(plan.position_pct * 100).toFixed(1)}%`} />
          </Col>
          <Col xs={12} md={6}>
            <Statistic title="当前净值" value={fmtAmountWan(plan.nav)} />
          </Col>
          <Col xs={12} md={6}>
            <Statistic title="下一档买入价" value={fmtPrice(plan.next_buy_price, 3)} />
          </Col>
          <Col xs={12} md={6}>
            <Statistic title="下一档卖出价" value={fmtPrice(plan.next_sell_price, 3)} />
          </Col>
        </Row>
        <Table
          size="small"
          rowKey={(r) => `${r.side}-${r.price}`}
          pagination={false}
          dataSource={(plan.levels ?? []).slice().sort((a, b) => b.price - a.price)}
          columns={[
            { title: '方向', dataIndex: 'side', width: 70, render: (s: string) => (s === 'buy' ? <Tag color="red">买入</Tag> : <Tag color="green">卖出</Tag>) },
            { title: '触发价', dataIndex: 'price', align: 'right', render: (v: number) => fmtPrice(v, 3) },
            { title: '数量', dataIndex: 'shares', align: 'right', render: fmtShares },
            { title: '金额', dataIndex: 'amount', align: 'right', render: (v: number) => fmtAmountWan(v) },
          ]}
        />
        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
          网格的状态取决于起算日：这里从 120 个交易日前开始回放。单边下跌时越跌越买、仓位会越来越重。
        </Typography.Text>
      </Space>
    </Card>
  )
}

