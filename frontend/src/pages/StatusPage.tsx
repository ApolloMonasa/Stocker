import { useRef, useState } from 'react'
import { App, Button, Card, Empty, Input, Radio, Space, Table, Tag, Typography } from 'antd'
import { SyncOutlined, ThunderboltOutlined, LineChartOutlined } from '@ant-design/icons'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import { ADMIN_TOKEN_KEY, fetchRuns, triggerRunStrategy, triggerSync, triggerTrack } from '../api/client'
import { STRATEGY_OPTIONS, type RunItem } from '../api/types'

// 任务类型中文标签与说明
const KIND_LABELS: Record<string, { label: string; hint: string }> = {
  stock_list: { label: '股票列表同步', hint: '刷新全市场股票基础信息（名称/行业/上市日期/ST 标记）' },
  indexes: { label: '指数与交易日历', hint: '同步上证指数、沪深300 日线，并重建交易日历' },
  daily_bars_backfill: { label: '历史行情回填', hint: '冷启动全量回填个股日线（分批、支持断点续抓）' },
  daily_bars_incremental: { label: '增量行情同步', hint: '每只股票从最后入库日补到最新（含漏抓补数）' },
  financials: { label: '财务指标同步', hint: '按报告期抓取财务数据（含公告日，用于因子计算）' },
}

function kindLabel(kind: string): { label: string; hint: string } {
  if (KIND_LABELS[kind]) return KIND_LABELS[kind]
  // 策略运行记录格式：strategy:multi_factor:2026-W38
  if (kind.startsWith('strategy:')) {
    const [, code, week] = kind.split(':')
    return {
      label: `策略运行 · ${code === 'multi_factor' ? '多因子等权' : code}（${week}）`,
      hint: '对该周生成推荐：股票池过滤 → 因子打分 → 选出 Top 10',
    }
  }
  return { label: kind, hint: '' }
}

// 把 detail JSON 翻译成一句话
function describeDetail(kind: string, detail: string): string {
  if (!detail) return '—'
  try {
    const d = JSON.parse(detail) as Record<string, unknown>
    if (d.error) return `失败原因：${String(d.error).slice(0, 120)}`
    const n = (k: string) => (d[k] == null ? '' : String(d[k]))
    if (kind === 'stock_list') {
      return `入库 ${n('stocks')} 只股票${d.delisted ? `，标记退市 ${n('delisted')} 只` : ''}`
    }
    if (kind === 'indexes') return `指数日线已更新，交易日历已重建`
    if (kind === 'daily_bars_backfill' || kind === 'daily_bars_incremental') {
      const el = d.elapsed_sec ? `，耗时 ${Math.round(Number(d.elapsed_sec))} 秒` : ''
      return `处理 ${n('stocks')} 只：成功 ${n('done')}、失败 ${n('failed')}，入库/更新 ${n('rows')} 行${el}`
    }
    if (kind === 'financials') {
      const el = d.elapsed_sec ? `，耗时 ${Math.round(Number(d.elapsed_sec))} 秒` : ''
      return `处理 ${n('stocks')} 只：成功 ${n('done')}、失败 ${n('failed')}，入库财报 ${n('rows')} 期${el}`
    }
    if (kind.startsWith('strategy:')) {
      return `数据截至 ${n('data_date')}：股票池 ${n('pool')} 只 → 推荐 ${n('selected')} 只`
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
  return (
    <Radio.Group
      value={value}
      onChange={(e) => {
        setValue(e.target.value)
        picked.current = e.target.value
      }}
    >
      <Space direction="vertical">
        {STRATEGY_OPTIONS.map((o) => (
          <Radio key={o.code} value={o.code}>
            {o.label} <span style={{ color: 'var(--text-2)' }}>· {o.desc}</span>
          </Radio>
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
        const { label } = kindLabel(k)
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
    <Card
      title="运行状态"
      extra={
        <Space wrap>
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
                    const label = STRATEGY_OPTIONS.find((o) => o.code === algo)?.label ?? algo
                    const r = await triggerRunStrategy(algo)
                    return { msg: `${label}完成：${r.week} 推荐 ${r.recommended} 只` }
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
      }
    >
      <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
        这是系统的后台任务流水：每一次数据抓取和策略计算都会留下一条记录（谁在什么时间跑了什么、结果如何）。
        日常由定时任务自动执行——交易日 17:00 同步行情、周五 18:00 生成推荐、交易日 18:00 更新推荐绩效；
        上方按钮可随时手动触发同样的任务。冷启动顺序：同步指数 → 增量同步（首次为全量回填）→ 同步财务 →
        运行策略。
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
