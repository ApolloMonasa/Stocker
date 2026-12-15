import { useLayoutEffect, useRef, useState } from 'react'
import { Alert, App, Button, Input, type InputRef, Modal, Popconfirm, Space, Tag, Typography } from 'antd'
import { CheckCircleOutlined, ExportOutlined, KeyOutlined } from '@ant-design/icons'
import { useSearchParams } from 'react-router-dom'
import { actionError, configureTushare, type TokenAction, type TokenSource } from '../api/setup'
import type { BasicsStatus } from '../api/types'

const sourceText = { none: '未配置 · 可选', local: '已保存', environment: '由环境变量管理' }

export default function TushareSettings({ source, basics, locked, refresh }: {
  source: TokenSource
  basics: BasicsStatus | null
  locked: boolean
  refresh: () => Promise<unknown>
}) {
  const { message } = App.useApp()
  const [params, setParams] = useSearchParams()
  const [token, setToken] = useState('')
  const [error, setError] = useState('')
  const [verified, setVerified] = useState('')
  const [pending, setPending] = useState<TokenAction>()
  const tokenInput = useRef<InputRef>(null)
  const closeButton = useRef<HTMLButtonElement>(null)
  const open = params.get('setup') === 'tushare'
  const managed = source === 'environment'
  const desktop = location.protocol === 'app:'
  const trusted = desktop || window.isSecureContext
  // 禁用提交控件或关闭替换确认框都会丢失焦点。让 Esc 和 Tab 回到弹窗，
  // 用户已在弹窗内选择其他控件时则保留其焦点。
  useLayoutEffect(() => {
    if (!open || pending || (!error && !verified)) return
    const input = tokenInput.current?.input
    const target = error && input && !input.disabled ? input : closeButton.current
    if (!target || target.closest('[role="dialog"]')?.contains(document.activeElement)) return
    target.focus({ preventScroll: true })
  }, [open, pending, error, verified])

  const switchDialog = (show: boolean) => {
    setToken('')
    setError('')
    setVerified('')
    setParams((previous) => {
      const next = new URLSearchParams(previous)
      if (show) next.set('setup', 'tushare')
      else next.delete('setup')
      return next
    }, { replace: true })
  }
  async function apply(action: TokenAction) {
    if (pending) return
    setPending(action)
    setError('')
    setVerified('')
    try {
      const result = await configureTushare(action, action === 'save' ? token.trim() : undefined)
      if (action === 'check') {
        setVerified(result.message)
      } else {
        setToken('')
        await refresh()
        switchDialog(false)
        message.success(result.message, 5)
      }
    } catch (e) {
      setError(actionError(e))
      void refresh()
    } finally {
      setPending(undefined)
    }
  }
  const cannotSave = locked || !!pending || !token.trim() || !trusted
  return (
    <section className="setup-provider">
      <KeyOutlined className="setup-provider-icon" />
      <div>
        <Space wrap size={8}><strong>Tushare Pro</strong><Tag bordered={false} color={source === 'none' ? 'default' : 'processing'}>{sourceText[source]}</Tag></Space>
        <div className="setup-note">
          {source === 'none'
            ? '不填也能用东方财富、腾讯和新浪。红利、小市值、高增长等策略需要 Tushare 每日指标。'
            : '每日指标需要单独的接口权限，服务运行时会按额度自动补充。'}
        </div>
        {source !== 'none' && basics && basics.max_per_day > 0 && (
          <div className="setup-note">
            每日指标近 24 小时已调用 {basics.recent_calls} / {basics.max_per_day} 次
            {basics.next_call_at && `，下次可调用时间 ${basics.next_call_at}`}
            {basics.candidates > 0 && `。历史决策日已覆盖 ${basics.have} / ${basics.candidates} 期`}。
          </div>
        )}
      </div>
      <Button
        onClick={() => switchDialog(true)}
        onKeyDown={(event) => {
          // 打开动画结束前，焦点还在这个按钮上，弹窗收不到 Esc。
          if (event.key !== 'Escape' || !open || pending) return
          event.stopPropagation()
          switchDialog(false)
        }}
      >
        {source === 'none' ? '配置 Tushare' : '管理 Tushare'}
      </Button>
      <Modal
        title="Tushare 数据源"
        open={open}
        width={550}
        onCancel={() => switchDialog(false)}
        closable={!pending}
        keyboard={!pending}
        maskClosable={!pending}
        destroyOnHidden
        footer={
          <div className="setup-modal-footer">
            {source === 'local' && (
              <Popconfirm
                title="移除本实例的 Tushare Token？"
                description="所有账号将改用公开数据源，已下载的数据会保留。"
                onConfirm={() => apply('clear')} okText="移除" cancelText="取消"
              >
                <Button danger type="text" disabled={locked || !!pending} loading={pending === 'clear'}>移除 Token</Button>
              </Popconfirm>
            )}
            <Space wrap>
              <Button ref={closeButton} disabled={!!pending} onClick={() => switchDialog(false)}>关闭</Button>
              {source !== 'none' && <Button disabled={!!pending} loading={pending === 'check'} onClick={() => apply('check')}>验证当前配置</Button>}
              {!managed && (source === 'local' ? (
                <Popconfirm
                  title="替换本实例的 Token？" description="验证通过后，所有账号都将使用新配置。"
                  onConfirm={() => apply('save')} okText="验证并替换" cancelText="取消"
                >
                  <Button type="primary" disabled={cannotSave} loading={pending === 'save'}>验证并替换</Button>
                </Popconfirm>
              ) : <Button type="primary" disabled={cannotSave} loading={pending === 'save'} onClick={() => apply('save')}>验证并保存</Button>)}
            </Space>
          </div>
        }
      >
        <div className="setup-guide">
          <p>Token 是个人访问 Tushare 数据的凭证，与 Stocker 登录密码分开使用。</p>
          <ol>
            <li>打开 <Typography.Link href="https://tushare.pro/" target="_blank" rel="noopener noreferrer">Tushare 官网 <ExportOutlined /></Typography.Link>，注册或登录自己的账号。</li>
            <li>在右上角进入「个人中心」，打开「账号与 TOKEN」。</li>
            <li>点击「复制」，{managed ? '按下方说明更新配置。' : '将完整的 Token 粘贴到下方。'} <Typography.Link href="https://tushare.pro/document/1?doc_id=39" target="_blank" rel="noopener noreferrer">查看官方图解 <ExportOutlined /></Typography.Link></li>
          </ol>
          {managed ? (
            <Alert type="info" showIcon message="此实例已设置 TUSHARE_TOKEN"
              description={desktop
                ? '请从菜单「数据 → 打开配置文件」修改 TUSHARE_TOKEN，保存后选择「数据 → 重启后台服务」。'
                : '请在行情服务的环境变量或 .env 文件中修改 TUSHARE_TOKEN，保存后重启后台服务。使用容器部署时请重新创建行情容器。'} />
          ) : !trusted ? (
            <Alert type="warning" showIcon message="当前连接未加密" description="请使用 HTTPS、在服务所在设备通过 localhost 访问，或在行情服务的 .env 中设置 TUSHARE_TOKEN。" />
          ) : (
            <div>
              <label htmlFor="tushare-token"><strong>{source === 'local' ? '新的 Token' : 'Tushare Token'}</strong></label>
              <Input.Password ref={tokenInput} id="tushare-token" autoComplete="off" spellCheck={false} disabled={locked || !!pending} value={token}
                placeholder="仅粘贴 Token，不含 TUSHARE_TOKEN="
                onChange={(e) => { setToken(e.target.value); setError(''); setVerified('') }}
                onPressEnter={() => { if (source === 'none' && !cannotSave) void apply('save') }}
              />
              <div className="setup-note">保存在{desktop ? '本台电脑的应用数据目录' : '行情服务所在设备'}，同一实例的账号共用额度。仅在你信任的实例上保存，请勿分享给他人。</div>
            </div>
          )}
          <div className="setup-note">
            验证只查一次普通日线，成功后可直接使用。<Typography.Link href="https://tushare.pro/document/2?doc_id=32" target="_blank" rel="noopener noreferrer">每日指标权限 <ExportOutlined /></Typography.Link> 由 Tushare 单独授予。
          </div>
          {locked && !managed && <Alert type="info" message="同步进行中，请在任务结束后修改 Token。" showIcon />}
          {error && <Alert type="error" showIcon message={error} />}
          {verified && <Alert type="success" showIcon icon={<CheckCircleOutlined />} message={verified} />}
        </div>
      </Modal>
    </section>
  )
}
