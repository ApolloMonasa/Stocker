import { useState } from 'react'
import { Alert, App, Button, Card, Progress, Tag, Typography } from 'antd'
import { CheckCircleOutlined, CloudDownloadOutlined, DatabaseOutlined, LoadingOutlined, RightOutlined } from '@ant-design/icons'
import { Link } from 'react-router-dom'
import { actionError, describeSyncMessage, hasInitialData, startInitialization, type DataStatus, type Initialization, type SetupStep } from '../api/setup'
import type { BasicsStatus } from '../api/types'
import TushareSettings from './TushareSettings'
import './SetupCard.css'

const names: Record<string, string> = {
  stock_list: '股票列表', indexes: '指数与交易日历', etf: 'ETF 行情', incremental: '股票日线',
  financials: '财务数据', basics: '每日指标', recommendations: '周度推荐',
}
const labels: Record<SetupStep['status'], string> = {
  pending: '待执行', running: '进行中', skipped: '已跳过', success: '已完成', waiting: '待更新',
  failed: '失败', warning: '需关注', interrupted: '已中断',
}
const headings = {
  running: '正在初始化', success: '基础数据已就绪', partial: '部分数据待补充',
  failed: '初始化未完成', interrupted: '初始化已中断',
}

function SetupProgress({ run, data }: { run: Initialization; data: DataStatus }) {
  const [expanded, setExpanded] = useState(false)
  const current = run.steps.find((s) => s.status === 'running')
  const index = current ? run.steps.indexOf(current) : 0
  const summary = (['success', 'warning', 'waiting', 'skipped', 'failed', 'interrupted'] as const)
    .map(status => {
      const count = run.steps.filter(s => s.status === status).length
      return count ? `${labels[status]} ${count} 步` : ''
    }).filter(Boolean).join('，')
  const needsBasics = data.token_source !== 'none' && (!data.basics_date || data.basics_date < data.calendar_date)
  const issues = run.steps.filter((s) => ['warning', 'failed', 'interrupted'].includes(s.status) &&
    (s.kind !== 'basics' || needsBasics || s.status !== 'warning'))
  const waiting = needsBasics && run.steps.find((s) => s.kind === 'basics' && s.status === 'waiting')
  const rec = run.steps.find((s) => s.kind === 'recommendations')
  const progress = run.status === 'running'
  return (
    <div className="setup-progress">
      <div className="setup-line">
        <div role="status">
          {progress ? <LoadingOutlined /> : run.status === 'success' ? <CheckCircleOutlined /> : null}
          <strong> {headings[run.status]}{current && ` · ${names[current.kind]}`}</strong>
          <span className="setup-note">　{progress ? '任务' : '上次初始化'} #{run.id} · {progress
            ? current ? `第 ${index + 1} / ${run.steps.length} 步` : '正在准备'
            : summary}</span>
        </div>
        <Button type="link" size="small" onClick={() => setExpanded(!expanded)} aria-expanded={expanded}>
          {expanded ? '收起步骤' : '查看步骤'} <RightOutlined rotate={expanded ? 90 : 0} />
        </Button>
      </div>
      {progress && <Progress showInfo={false} size="small" percent={Math.round(index / run.steps.length * 100)} status="active" />}
      {current?.message && !expanded && <div className="setup-note">{current.message}</div>}
      {!expanded && issues.map((s) => (
        <Alert key={s.kind} type={s.status === 'failed' ? 'error' : 'warning'} showIcon
          message={`${names[s.kind]} · ${describeSyncMessage(s.message)}`} />
      ))}
      {!expanded && waiting && <div className="setup-note">每日指标 · {describeSyncMessage(waiting.message)}</div>}
      {!expanded && !progress && run.status === 'failed' && !!data.index_date && data.etfs > 0 && (
        <div className="setup-note">指数和 {data.etfs} 只 ETF 已有行情，可以先<Link to="/etf">查看 ETF 信号</Link>。</div>
      )}
      {!expanded && !progress && rec && ['success', 'waiting'].includes(rec.status) && (
        <div className="setup-note">
          {rec.message}　{rec.status === 'success' && (
            <Link to={`/?from=initialization${rec.week ? '&week=' + encodeURIComponent(rec.week) : ''}`}>查看推荐</Link>
          )}
        </div>
      )}
      {expanded && (
        <ol className="setup-steps">
          {run.steps.map((s) => (
            <li key={s.kind}>
              <span>{names[s.kind]}</span>
              <Tag bordered={false} color={({ success: 'success', running: 'processing', failed: 'error', warning: 'warning', interrupted: 'warning', pending: 'default', skipped: 'default', waiting: 'default' })[s.status]}>
                {labels[s.status]}
              </Tag>
              <span className="setup-note">{describeSyncMessage(s.message)}</span>
            </li>
          ))}
        </ol>
      )}
    </div>
  )
}

export default function SetupCard({ data, basics, run, refresh, disabled }: {
  data: DataStatus
  basics: BasicsStatus | null
  run: Initialization | null
  refresh: () => Promise<unknown>
  disabled: boolean
}) {
  const { message } = App.useApp()
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState('')
  const active = run?.status === 'running'
  const retry = run && ['failed', 'interrupted', 'partial'].includes(run.status)
  const ready = hasInitialData(data)
  async function start() {
    if (starting || active) return
    setError('')
    setStarting(true)
    try {
      const result = await startInitialization()
      message.success(result.message)
      await refresh()
    } catch (e) {
      setError(actionError(e))
    } finally {
      setStarting(false)
    }
  }
  const tiles = [
    ['股票列表', data.stocks ? `${data.stocks.toLocaleString()} 只` : ''],
    ['指数与日历', data.index_date && data.calendar_date ? data.index_date : ''],
    ['ETF 行情', data.etfs ? `${data.etfs} / ${data.etf_total} 只` : ''],
    ['股票日线', data.bars_date],
    ['财务数据', data.financial_stocks ? `${data.financial_stocks.toLocaleString()} 只` : ''],
    ['每日指标', data.basics_date || (data.token_source === 'none' ? '可选' : '')],
  ]
  return (
    <Card className="setup-card">
      <div className="setup-line">
        <div>
          <Typography.Title level={4}><DatabaseOutlined /> 数据初始化</Typography.Title>
          <div className="setup-note">
            {active ? '可以离开此页。请保持后台服务运行，桌面版请勿退出应用。'
              : retry ? '继续时会重新检查已入库的数据，保留已有记录。'
              : ready ? '已有数据会保留。需要更新最新行情时可在下方单独同步。'
              : `自动下载近 ${data.history_years} 年行情、指数和财报。首次可能需要数小时，桌面版请保持开启。`}
          </div>
        </div>
        <Button type="primary" size="large" icon={<CloudDownloadOutlined />} onClick={start} loading={active || starting} disabled={disabled}>
          {active ? '初始化中' : retry ? '继续初始化' : ready ? '检查并补齐' : '一键初始化'}
        </Button>
      </div>
      {error && <Alert type="error" showIcon message={error} />}
      {run && <SetupProgress key={run.id} run={run} data={data} />}
      <dl className="setup-data">
        {tiles.map(([label, value]) => (
          <div key={label}><dt>{label}</dt><dd className={value && value !== '可选' ? '' : 'is-empty'}>{value || '待同步'}</dd></div>
        ))}
      </dl>
      <TushareSettings source={data.token_source} basics={basics} locked={active || starting || data.syncing} refresh={refresh} />
    </Card>
  )
}
