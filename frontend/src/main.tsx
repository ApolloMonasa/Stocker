import React from 'react'
import ReactDOM from 'react-dom/client'
import { ConfigProvider, App as AntApp } from 'antd'
import zhCN from 'antd/locale/zh_CN'
import dayjs from 'dayjs'
import 'dayjs/locale/zh-cn'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { BrowserRouter } from 'react-router-dom'
import App from './App'
import { ThemeProvider, useTheme } from './theme/ThemeContext'
import { getAntdTheme } from './theme/index'
import './index.css'

dayjs.locale('zh-cn')

const queryClient = new QueryClient({
  defaultOptions: {
    queries: { retry: 1, refetchOnWindowFocus: false },
    // 用户触发的计算与同步立即返回结果或失败，不在恢复连接后重放。
    mutations: { networkMode: 'always', retry: false },
  },
})

function ThemedApp() {
  const { mode } = useTheme()
  // 两套配色共用组件样式，切换主题只替换 Ant Design 的变量值。
  return (
    <ConfigProvider locale={zhCN} theme={{ ...getAntdTheme(mode), cssVar: { key: 'stocker' } }}>
      <AntApp>
        <BrowserRouter>
          <App />
        </BrowserRouter>
      </AntApp>
    </ConfigProvider>
  )
}

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <ThemedApp />
      </ThemeProvider>
    </QueryClientProvider>
  </React.StrictMode>,
)
