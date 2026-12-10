import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { App as AntApp, Button, Result, Spin } from 'antd'
import { onlineManager, useQueryClient } from '@tanstack/react-query'
import { fetchMe, logout, type AuthUser } from './api/client'
import LoginPage from './components/LoginPage'
import { Route, Routes } from 'react-router-dom'
import AppLayout from './components/AppLayout'
import RecommendationsPage from './pages/RecommendationsPage'
import StockDetailPage from './pages/StockDetailPage'
import BacktestPage from './pages/BacktestPage'
import StatusPage from './pages/StatusPage'
import EtfStrategiesPage from './pages/EtfStrategiesPage'
import LimitUpPage from './pages/LimitUpPage'

// 每次恢复窗口或发现会话失效时向网关核实，跨标签只广播状态变化。
const changeKey = 'stocker-session-change'

export default function App() {
  const cache = useQueryClient()
  const { message } = AntApp.useApp()
  const [user, setUser] = useState<AuthUser | null>()
  const [failed, setFailed] = useState(false)
  const blocker = useRef<HTMLDialogElement>(null)
  const generation = useRef(0)
  const previous = useRef<number | undefined>(undefined)

  const apply = useCallback((u: AuthUser | null) => {
    if (previous.current !== u?.user_id || !u) cache.clear()
    // 网关已回应。桌面离线使用本机服务时，浏览器不一定会再发 online 事件。
    onlineManager.setOnline(true)
    previous.current = u?.user_id
    setFailed(false)
    setUser(u)
  }, [cache])

  const refresh = useCallback(async () => {
    const id = ++generation.current
    try {
      const u = await fetchMe()
      if (generation.current === id) apply(u)
    } catch {
      if (generation.current === id) {
        setFailed(true)
      }
    }
  }, [apply])

  useEffect(() => {
    const storage = (e: StorageEvent) => { if (e.key === changeKey) void refresh() }
    const visible = () => { if (!document.hidden) void refresh() }
    void refresh()
    window.addEventListener('offline', refresh)
    window.addEventListener('storage', storage)
    window.addEventListener('stocker-session-check', refresh)
    document.addEventListener('visibilitychange', visible)
    return () => {
      generation.current++
      window.removeEventListener('offline', refresh)
      window.removeEventListener('storage', storage)
      window.removeEventListener('stocker-session-check', refresh)
      document.removeEventListener('visibilitychange', visible)
    }
  }, [refresh])

  // 原生模态框同时遮住挂在 body 下的抽屉和弹窗，阻止键盘、鼠标操作后台页面。
  useLayoutEffect(() => {
    if (failed) blocker.current?.showModal()
    else blocker.current?.close()
  }, [failed])

  function change(u: AuthUser | null) {
    generation.current++
    apply(u)
    localStorage.setItem(changeKey, String(Date.now()))
  }

  async function signOut() {
    try {
      await logout()
      change(null)
    } catch {
      message.error('退出失败，请重试')
    }
  }

  return (
    <>
      <dialog ref={blocker} className="session-blocker" aria-label="暂时无法连接 Stocker" onCancel={(e) => e.preventDefault()}>
        <Result title="暂时无法连接 Stocker" extra={<Button onClick={refresh}>重试</Button>} />
      </dialog>
      {user === undefined ? (
        !failed && <Spin fullscreen tip="正在检查登录状态" />
      ) : !user ? (
        <LoginPage onLogin={change} />
      ) : (
        <AntApp key={user.user_id} style={failed ? { display: 'none' } : undefined}>
          <Routes>
            <Route element={<AppLayout user={user} onLogout={signOut} />}>
              <Route index element={<RecommendationsPage />} />
              <Route path="stocks/:code" element={<StockDetailPage />} />
              <Route path="etf" element={<EtfStrategiesPage />} />
              <Route path="limit-up" element={<LimitUpPage />} />
              <Route path="backtest" element={<BacktestPage />} />
              <Route path="status" element={<StatusPage />} />
            </Route>
          </Routes>
        </AntApp>
      )}
    </>
  )
}
