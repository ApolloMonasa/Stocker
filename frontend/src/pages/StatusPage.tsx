import { useRef, useState } from 'react'
import { App, Button, Card, Empty, Input, Radio, Space, Table, Tag, Typography } from 'antd'
import { SyncOutlined, ThunderboltOutlined, LineChartOutlined } from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import { ADMIN_TOKEN_KEY, fetchRuns, triggerRunStrategy, triggerSync, triggerTrack } from '../api/client'
import { useStrategies } from '../api/strategies'
import type { RunItem } from '../api/types'

// 任务类型中文标签与说明
const KIND_LABELS: Record<string, { label: string; hint: string }> = {
  stock_list: { label: '股票列表同步', hint: '刷新全市场股票基础信息（名称/行业/上市日期/ST 标记）' },
  indexes: { label: '指数与交易日历', hint: '同步上证指数、沪深300 日线，并重建交易日历' },
  daily_bars_backfill: { label: '历史行情回填', hint: '冷启动全量回填个股日线（分批、支持断点续抓）' },
  daily_bars_incremental: { label: '增量行情同步', hint: '每只股票从最后入库日补到最新（含漏抓补数）' },
  financials: { label: '财务指标同步', hint: '按报告期抓取财务数据（含公告日，用于因子计算）' },
  etf_bars: { label: 'ETF 行情同步', hint: '刷新 ETF 标的池日线，供择时 / 轮动 / 配置 / 网格类策略出信号' },
  bars_by_date: { label: '按日行情与复权因子', hint: '按交易日补全市场行情（含昨收），并按昨收链式重算复权因子；需 TUSHARE_TOKEN' },
  basics: {
    label: '每日指标同步',
    hint: '股息率 / 市值 / 估值截面，供红利、小市值、高增长策略使用；需 TUSHARE_TOKEN（接口限 1 次/小时、5 次/天）',
  },
  factors_refresh: { label: '复权因子补齐', hint: '逐股回填复权因子' },
  factors_by_date: { label: '按日复权因子', hint: '按交易日回填全市场复权因子' },
}

function kindLabel(kind: string, nameOf: (code: string) => string): { label: string; hint: string } {
  if (KIND_LABELS[kind]) return KIND_LABELS[kind]
  // 策略运行记录格式：strategy:multi_factor:2026-W38
  if (kind.startsWith('strategy:')) {
    const [, code, week] = kind.split(':')
    return {
      label: `策略运行 · ${nameOf(code)}（${week}）`,
      hint: '对该周生成推荐：股票池过滤 → 按策略规则打分 → 选出前 N 只',
    }
  }
  return { label: kind, hint: '' }
}

// 把 detail JSON 翻译成一句话
function describeDetail(kind: string, detail: string): string {
  if (!detail) return '—'
  try {
    const d = JSON.parse(detail) as Record<string, unknown>
    // 两种常见失败原样显示只会得到一长串报错，这里换成能照着做的提示：
    // · Tushare 股票列表接口按小时限次，超次后备的其它来源又没能提供列表
    //   （两个来源的错误会拼在一起，所以先判断 Tushare：这时 token 已经配了，再提示"去配置 token"就答非所问）
    // · 东财行情主机限流：连接建立后即被断开（EOF），重试无效；没配 Tushare 时股票列表、财务只有东财一个来源
    const message = String(d.error)
    if (/tushare stock_basic.*频率超限/.test(message)) {
      return 'Tushare 股票列表接口超出调用频次（该接口按小时限次），其它数据源也没能提供列表；一小时后再试'
    }
    if (/eastmoney get failed after \d+ tries.*EOF/.test(message)) {
      return '东财接口拒绝了请求（通常是限流或封 IP，数小时后恢复）；可稍后重试，或配置 TUSHARE_TOKEN 改走官方接口'
    }
    if (d.error) return `失败原因：${message.slice(0, 120)}`
    const n = (k: string) => (d[k] == null ? '' : String(d[k]))
    if (kind === 'stock_list') {
      return `入库 ${n('stocks')} 只股票${d.delisted ? `，标记退市 ${n('delisted')} 只` : ''}`
    }
    if (kind === 'indexes') {
      if (d.etf_error) return `指数与交易日历已更新，但 ETF 行情同步失败：${String(d.etf_error).slice(0, 100)}（可点「ETF 行情」重试）`
      return d.etf_bars != null ? `指数日线已更新，交易日历已重建，ETF 日线 ${n('etf_bars')} 行` : '指数日线已更新，交易日历已重建'
    }
    if (kind === 'daily_bars_backfill' || kind === 'daily_bars_incremental') {
      const el = d.elapsed_sec ? `，耗时 ${Math.round(Number(d.elapsed_sec))} 秒` : ''
      return `处理 ${n('stocks')} 只：成功 ${n('done')}、失败 ${n('failed')}，入库/更新 ${n('rows')} 行${el}`
    }
    if (kind === 'financials') {
      const el = d.elapsed_sec ? `，耗时 ${Math.round(Number(d.elapsed_sec))} 秒` : ''
      return `处理 ${n('stocks')} 只：成功 ${n('done')}、失败 ${n('failed')}，入库财报 ${n('rows')} 期${el}`
    }
    if (kind === 'daily_bars_incremental' && d.via === 'bars_by_date') return '已按日补全市场行情并重算复权因子'
    if (kind === 'bars_by_date') {
      if (d.message) return String(d.message)
      return `补行情 ${n('days')} 个交易日（${n('from')} ~ ${n('to')}），入库 ${n('rows')} 行，重算因子 ${n('factor_rows')} 行`
    }
    if (kind === 'etf_bars') return `更新 ETF ${n('etfs')} 只，入库 / 更新 ${n('rows')} 行`
    if (kind === 'basics') {
      const msg = d.message ? String(d.message) : ''
      if (d.dates_done != null) {
        // 历史补数：本次取了几个日期、决策日的覆盖进度
        const part = `取了 ${n('dates_done')} 个日期（入库 ${n('rows')} 行）；决策日 ${n('have')} / ${n('candidates')} 期已有截面`
        return msg ? `${part}；${msg}` : part
      }
      return msg || `入库 ${n('date')} 截面 ${n('rows')} 行`
    }
    if (kind.startsWith('strategy:')) {
      // 早期的运行记录没有股票池数量：缺了就不写这一段（否则显示成"股票池 只"）
      const pool = d.pool == null ? '' : `股票池 ${n('pool')} 只 → `
      return `数据截至 ${n('data_date')}：${pool}推荐 ${n('selected')} 只`
    }
    return detail.slice(0, 120)
  } catch {
    return detail.slice(0, 120)
  }
}

// StrategyPicker 弹窗内的算法单选：modal.confirm 的 content 是调用时的一次性快照，
// 父组件 state 变化不会重渲染弹窗——单选必须自持内部状态，
// 选中值经 ref 实时传出，供 onOk 回调读取（修复"选不动且实际总是跑默认算法"）。
function StrategyPicker({ picked }: { picked: { current: string } }) {
  const [value, setValue] = useState(picked.current)
  const strategies = useStrategies()
  return (
    <Radio.Group
      value={value}
      onChange={(e) => {
        setValue(e.target.value)
        picked.current = e.target.value
      }}
    >
      <Space direction="vertical" size="small">
        {strategies.stockGroups.map((g) => (
          <div key={g.category}>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              {g.label}
            </Typography.Text>
            <Space direction="vertical" size={0} style={{ marginTop: 2 }}>
              {g.items.map((s) => (
                <Radio key={s.code} value={s.code} disabled={!s.basics_ready}>
                  {s.name}
                  {!s.scheduled && (
                    <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 6 }}>
                      （训练耗时数分钟）
                    </Typography.Text>
                  )}
                  {/* 依赖每日指标的策略在截面入库前选不了：写明原因，免得只看到一个灰掉的名字 */}
                  {!s.basics_ready && (
                    <Typography.Text type="secondary" style={{ fontSize: 12, marginLeft: 6 }}>
                      （等每日指标同步）
                    </Typography.Text>
                  )}
                </Radio>
              ))}
            </Space>
          </div>
        ))}
      </Space>
    </Radio.Group>
  )
}

// 运行状态：数据同步/策略运行记录 + 手动触发
export default function StatusPage() {
  const { message, modal } = App.useApp()
  const queryClient = useQueryClient()
  const [busy, setBusy] = useState<string | null>(null)
  const pickedAlgo = useRef('multi_factor') // 弹窗选中值的实时载体（跨弹窗保留上次选择）
  const runsQuery = useQuery({ queryKey: ['runs'], queryFn: () => fetchRuns(30), refetchInterval: 10_000 })
  const strategies = useStrategies()

  const withBusy = async (key: string, fn: () => Promise<{ msg: string }>) => {
    setBusy(key)
    try {
      const { msg } = await fn()
      message.success(msg)
      setTimeout(() => queryClient.invalidateQueries({ queryKey: ['runs'] }), 1500)
    } catch (e) {
      message.error(`失败：${(e as Error).message}`)
    } finally {
      setBusy(null)
    }
  }

  const columns: ColumnsType<RunItem> = [
    { title: '开始时间', dataIndex: 'started_at', width: 160 },
    {
      title: '任务',
      dataIndex: 'kind',
      width: 280,
      render: (k: string) => {
        const { label } = kindLabel(k, strategies.nameOf)
        return <Typography.Text>{label}</Typography.Text>
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 90,
      render: (s: RunItem['status']) => (
        <Tag color={s === 'success' ? 'green' : s === 'failed' ? 'red' : 'processing'}>{s}</Tag>
      ),
    },
    {
      title: '结果',
      dataIndex: 'detail',
      ellipsis: true,
      render: (d: string, r) => describeDetail(r.kind, d),
    },
  ]

  return (
    <Card title="运行状态">
      {/* 按钮放在卡片内部单独一行：按钮有十个，塞进标题栏会把标题挤成省略号 */}
      <div style={{ marginBottom: 12 }}>
        <Space wrap>
          {/* 股票列表是行情、财务同步的遍历范围：新库不同步它，后两个任务只会"处理 0 只"并显示成功 */}
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={busy === 'stock_list'}
            onClick={() =>
              withBusy('stock_list', async () => {
                const r = await triggerSync('stock_list')
                return { msg: `股票列表同步已触发（run_id=${r.run_id}）` }
              })
            }
          >
            同步股票列表
          </Button>
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={busy === 'incremental'}
            onClick={() =>
              withBusy('incremental', async () => {
                const r = await triggerSync('incremental')
                return { msg: `增量同步已触发（run_id=${r.run_id}）` }
              })
            }
          >
            增量同步
          </Button>
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={busy === 'financials'}
            onClick={() =>
              withBusy('financials', async () => {
                const r = await triggerSync('financials')
                return { msg: `财务同步已触发（run_id=${r.run_id}），全市场约需 20~30 分钟` }
              })
            }
          >
            同步财务
          </Button>
          <Button
            size="small"
            icon={<SyncOutlined spin={busy === 'indexes'} />}
            loading={busy === 'indexes'}
            onClick={() =>
              withBusy('indexes', async () => {
                const r = await triggerSync('indexes')
                return { msg: `指数与日历同步已触发（run_id=${r.run_id}）` }
              })
            }
          >
            同步指数
          </Button>
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={busy === 'etf'}
            onClick={() =>
              withBusy('etf', async () => {
                const r = await triggerSync('etf')
                return { msg: `ETF 行情同步已触发（run_id=${r.run_id}）` }
              })
            }
          >
            ETF 行情
          </Button>
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={busy === 'basics'}
            onClick={() =>
              withBusy('basics', async () => {
                const r = await triggerSync('basics')
                return { msg: `每日指标同步已触发（run_id=${r.run_id}）：只取最新交易日的截面，已有或当天数据未发布（17:00 后）则不调用` }
              })
            }
          >
            每日指标
          </Button>
          <Button
            size="small"
            icon={<SyncOutlined />}
            loading={busy === 'basics_backfill'}
            onClick={() =>
              withBusy('basics_backfill', async () => {
                const r = await triggerSync('basics_backfill', { count: '5' })
                return {
                  msg: `每日指标历史补数已触发（run_id=${r.run_id}）：Tushare 限 1 次/小时、5 次/天，一次通常只能补 1 个决策日；系统每半小时自动续补，不必反复点击`,
                }
              })
            }
          >
            补指标历史
          </Button>
          <Button
            size="small"
            icon={<LineChartOutlined />}
            loading={busy === 'track'}
            onClick={() =>
              withBusy('track', async () => {
                const r = await triggerTrack()
                return { msg: `绩效跟踪完成（更新 ${r.updated} 条）` }
              })
            }
          >
            绩效跟踪
          </Button>
          <Button
            size="small"
            type="primary"
            ghost
            icon={<ThunderboltOutlined />}
            loading={busy === 'strategy'}
            onClick={() =>
              modal.confirm({
                title: '立即运行策略生成本周推荐？',
                content: <StrategyPicker picked={pickedAlgo} />,
                okText: '运行',
                cancelText: '取消',
                onOk: () => {
                  const algo = pickedAlgo.current
                  return withBusy(`strategy:${algo}`, async () => {
                    const label = strategies.nameOf(algo)
                    const r = await triggerRunStrategy(algo)
                    return { msg: r.message ? `${label}：${r.message}` : `${label}完成：${r.week} 推荐 ${r.recommended} 只` }
                  })
                },
              })
            }
          >
            运行策略
          </Button>
          <Input.Password
            size="small"
            style={{ width: 140 }}
            placeholder="管理令牌"
            defaultValue={localStorage.getItem(ADMIN_TOKEN_KEY) ?? ''}
            onChange={(e) => {
              const v = e.target.value.trim()
              if (v) localStorage.setItem(ADMIN_TOKEN_KEY, v)
              else localStorage.removeItem(ADMIN_TOKEN_KEY)
            }}
            title="公网部署设置了 ADMIN_TOKEN 时填写；本地部署留空"
          />
        </Space>
      </div>
      {/* 说明分条列出：定时任务、每日指标的滴灌、冷启动顺序，挤成一段就没法读了 */}
      <Typography.Paragraph type="secondary" style={{ marginBottom: 12, fontSize: 13 }}>
        这里是系统的后台任务流水：每一次数据抓取和策略计算都会留下一条记录（什么时间跑了什么、结果如何）。
        上方按钮可随时手动触发同样的任务，日常则由定时任务自动执行：
        <ul style={{ margin: '4px 0 0', paddingLeft: 18 }}>
          <li>
            交易日 17:00 同步行情与 ETF，18:00 运行到期策略并更新推荐绩效——周度策略在其所在周的最后一个交易日，
            红利类月度策略在每月最后一个交易日。
          </li>
          <li>
            每日指标（股息率 / 市值）是例外：Tushare 对这个接口限 1 次/小时、5 次/天，所以每半小时检查一次——先保证最新交易日的截面，
            再用富余的额度补一个历史决策日（周末也补）。补齐 5 年的决策日大约要两个月，在此之前红利、小市值、高增长类策略的回测
            只覆盖已有截面的区间。
          </li>
          <li>
            冷启动顺序：同步股票列表 → 同步指数（含交易日历与 ETF 行情）→ 增量同步（首次为全量回填）→ 同步财务 → 运行策略；
            红利、小市值、高增长类策略还要等每日指标（需 TUSHARE_TOKEN）。
          </li>
        </ul>
      </Typography.Paragraph>
      <Table<RunItem>
        rowKey={(r) => `${r.kind}-${r.id}`}
        columns={columns}
        dataSource={runsQuery.data?.runs ?? []}
        loading={runsQuery.isLoading}
        locale={{
          emptyText: <Empty description="暂无运行记录" image={Empty.PRESENTED_IMAGE_SIMPLE} />,
        }}
        pagination={false}
        size="middle"
      />
    </Card>
  )
}
