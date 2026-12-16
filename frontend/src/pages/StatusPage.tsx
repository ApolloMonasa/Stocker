import { useRef, useState } from 'react'
import { Alert, App, Button, Card, Empty, Radio, Space, Table, Tag, Tooltip, Typography } from 'antd'
import { SyncOutlined, ThunderboltOutlined, LineChartOutlined } from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import { fetchRuns, triggerRunStrategy, triggerSync, triggerTrack } from '../api/client'
import { useStrategies } from '../api/strategies'
import { actionError, describeSyncMessage, useSetup } from '../api/setup'
import SetupCard from '../components/SetupCard'
import type { RunItem } from '../api/types'

// 任务类型中文标签与说明
const KIND_LABELS: Record<string, { label: string; hint: string }> = {
  stock_list: { label: '股票列表同步', hint: '刷新全市场股票基础信息（名称/行业/上市日期/ST 标记）' },
  indexes: { label: '指数与交易日历', hint: '同步上证指数、沪深300 日线，并重建交易日历' },
  daily_bars_backfill: { label: '历史行情回填', hint: '冷启动全量回填个股日线（分批、支持断点续抓）' },
  daily_bars_incremental: { label: '增量行情同步', hint: '每只股票从最后入库日补到最新（含漏抓补数）' },
  financials: { label: '财务指标同步', hint: '按报告期抓取财务数据（含公告日，用于因子计算）' },
  etf_bars: { label: 'ETF 行情同步', hint: '刷新 ETF 标的池日线，供择时 / 轮动 / 配置 / 网格类策略出信号' },
  bars_by_date: { label: '按日行情与复权因子', hint: '按交易日补全市场行情（含昨收），并按昨收链式重算复权因子；需先配置 Tushare' },
  basics: {
    label: '每日指标同步',
    hint: '股息率 / 市值 / 估值截面，供红利、小市值、高增长策略使用；需先配置 Tushare（接口限 1 次/小时、5 次/天）',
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
    if (d.error) return describeSyncMessage(String(d.error))
    if (d.total) return `已处理 ${d.processed} / ${d.total} ${d.unit}`
    const n = (k: string) => (d[k] == null ? '' : String(d[k]))
    if (kind === 'stock_list') {
      return `入库 ${n('stocks')} 只股票${d.delisted ? `，标记退市 ${n('delisted')} 只` : ''}${d.message ? `。${d.message}` : ''}`
    }
    if (kind === 'indexes') {
      if (d.calendar_error) return `指数已更新，未来日历未能延伸。${describeSyncMessage(String(d.calendar_error))}`
      if (d.etf_error) return `指数与交易日历已更新，但 ETF 行情同步失败：${describeSyncMessage(String(d.etf_error))}（可点「ETF 行情」重试）`
      return d.etf_bars != null ? `指数日线已更新，交易日历已重建，ETF 日线 ${n('etf_bars')} 行` : '指数日线已更新，交易日历已重建'
    }
    if (kind === 'bars_by_date' || d.via === 'bars_by_date') {
      if (d.message) return String(d.message)
      if (d.days == null) return '已按日补全市场行情并重算复权因子'
      return `补行情 ${n('days')} 个交易日（${n('from')} 至 ${n('to')}），入库 ${n('rows')} 行，重算因子 ${n('factor_rows')} 行`
    }
    if (kind === 'daily_bars_backfill' || kind === 'daily_bars_incremental') {
      const el = d.elapsed_sec ? `，耗时 ${Math.round(Number(d.elapsed_sec))} 秒` : ''
      return `处理 ${n('stocks')} 只：成功 ${n('done')}、失败 ${n('failed')}，入库/更新 ${n('rows')} 行${d.factor_failed ? `，复权失败 ${n('factor_failed')} 只` : ''}${el}`
    }
    if (kind === 'financials') {
      if (!d.stocks) return '未处理股票，请先同步股票列表再重试'
      const el = d.elapsed_sec ? `，耗时 ${Math.round(Number(d.elapsed_sec))} 秒` : ''
      return `处理 ${n('stocks')} 只：成功 ${n('done')}、失败 ${n('failed')}，入库财报 ${n('rows')} 期${el}`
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
  const setup = useSetup(true, true)
  const data = setup.data?.data
  const run = setup.data?.initialization ?? null
  const active = run?.status === 'running'
  const runsQuery = useQuery({ queryKey: ['runs'], queryFn: () => fetchRuns(30), refetchInterval: active || data?.syncing ? 4000 : 10_000 })
  const needStocks = data && !data.stocks ? '请先同步股票列表' : ''
  const needBasics = data?.token_source === 'none' ? '请先配置 Tushare' : data && !data.calendar_date ? '请先同步指数与日历' : ''
  const syncItems = [
    ['stock_list', '同步股票列表', ''],
    ['indexes', '同步指数', ''],
    ['etf', 'ETF 行情', ''],
    ['incremental', '增量同步', needStocks],
    ['financials', '同步财务', needStocks],
    ['basics', '每日指标', needBasics],
    ['basics_backfill', '补指标历史', needBasics],
  ]
  const refresh = () => Promise.all([setup.refetch(), runsQuery.refetch()])
  const strategies = useStrategies()

  const withBusy = async (key: string, fn: () => Promise<{ msg: string }>) => {
    setBusy(key)
    try {
      const { msg } = await fn()
      message.success(msg)
      await refresh()
      for (const q of ['strategies', 'recommendations', 'performance']) void queryClient.invalidateQueries({ queryKey: [q] })
    } catch (e) {
      message.error(actionError(e))
    } finally {
      setBusy(null)
    }
  }

  const columns: ColumnsType<RunItem> = [
    { title: '编号', dataIndex: 'id', width: 68 },
    { title: '开始时间', dataIndex: 'started_at', width: 164 },
    {
      title: '任务',
      dataIndex: 'kind',
      width: 186,
      render: (k: string) => {
        const { label, hint } = kindLabel(k, strategies.nameOf)
        return <Tooltip title={hint}><Typography.Text>{label}</Typography.Text></Tooltip>
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 90,
      render: (s: RunItem['status'], item) => {
        const warning = s === 'success' && /"(?:etf_error|calendar_error)"\s*:|"(?:failed|factor_failed)"\s*:\s*[1-9]/.test(item.detail)
        return warning
          ? <Tag color="warning">需关注</Tag>
          : <Tag color={s === 'success' ? 'success' : s === 'failed' ? 'error' : 'processing'}>
              {{ success: '成功', failed: '失败', running: '进行中' }[s] ?? s}
            </Tag>
      },
    },
    {
      title: '结果',
      dataIndex: 'detail',
      render: (d: string, r) => describeDetail(r.kind, d),
    },
  ]

  return (
    <div className="status-page">
      {setup.isError && (
        <Alert type="error" showIcon message="无法获取当前数据状态，请重试" action={<Button onClick={refresh}>重试</Button>} />
      )}
      {data ? <SetupCard data={data} basics={strategies.basics} run={run} refresh={refresh} disabled={!!busy || setup.isError} /> : setup.isLoading && <Card loading />}
      <Card title="手动操作" size="small">
        <Space wrap className="sync-actions">
          {syncItems.map(([key, label, reason]) => (
            <Tooltip key={key} title={active ? '初始化正在执行这些步骤' : reason}>
              <span>
                <Button size="small" icon={<SyncOutlined />} loading={busy === key}
                  disabled={!!busy || active || !!reason}
                  onClick={() => withBusy(key, async () => {
                    const r = await triggerSync(key, key === 'basics_backfill' ? { count: '5' } : undefined)
                    return { msg: r.message || `${label}已启动，任务 #${r.run_id}` }
                  })}>
                  {label}
                </Button>
              </span>
            </Tooltip>
          ))}
          <Button
            size="small"
            icon={<LineChartOutlined />}
            disabled={!!busy || active}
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
            disabled={!!busy || active || (!!data && !data.bars_date)}
            loading={!!busy?.startsWith('strategy:')}
            onClick={() =>
              modal.confirm({
                title: '选择要运行的选股策略',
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
        </Space>
        <div className="setup-note">
          {active ? '初始化期间，相关同步和选股步骤由后台依次执行。'
            : needStocks ? run ? '股票列表仍为空。请按上方提示排查后，点击「继续初始化」。' : '股票列表为空。首次使用建议点击「一键初始化」，系统会自动按顺序同步数据。'
            : needBasics ? `如需使用每日指标，${needBasics}。`
            : '每日指标优先更新最近交易日，再按接口额度自动补历史，无需重复点击。'}
        </div>
        <details className="setup-note sync-schedule">
          <summary>查看自动同步时间与数据限制</summary>
          默认按北京时间在交易日 17:00 同步行情和 ETF，18:00 运行到期策略并更新绩效。
          周度和月度名单在本周期最后一个交易日收盘行情到齐后生成。手动运行周度策略时，若本周尚未到齐，会沿用或补算上周的名单。
          桌面版退出期间不会执行定时任务。<br />
          配置 Tushare 且有权限后，默认在 9 至 23 时每半小时检查每日指标。为避免限流，默认间隔至少 61 分钟，24 小时最多 5 次。
          补齐近 5 年的历史决策日可能需要数月，回测只覆盖已入库的数据。
        </details>
      </Card>
      <Card title="运行记录" size="small" extra={<Button size="small" type="text" icon={<SyncOutlined spin={runsQuery.isFetching} />} onClick={refresh}>刷新</Button>}>
      {runsQuery.isError && <Alert type="warning" showIcon message="运行记录未能更新，请重试刷新" />}
      <Table<RunItem>
        rowKey={(r) => `${r.kind}-${r.id}`}
        columns={columns}
        dataSource={runsQuery.data?.runs ?? []}
        loading={runsQuery.isLoading}
        locale={{
          emptyText: <Empty description="暂无运行记录" image={Empty.PRESENTED_IMAGE_SIMPLE} />,
        }}
        scroll={{ x: 810 }}
        pagination={false}
        size="middle"
      />
      </Card>
    </div>
  )
}
