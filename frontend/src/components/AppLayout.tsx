import { Alert, Button, Grid, Layout, Menu, Tag, Tooltip, Typography } from 'antd'
import {
  DashboardOutlined,
  ExperimentOutlined,
  FundOutlined,
  MoonOutlined,
  RiseOutlined,
  StockOutlined,
  SunOutlined,
} from '@ant-design/icons'
import { Outlet, useLocation, useNavigate } from 'react-router-dom'
import { useTheme } from '../theme/ThemeContext'
import type { AuthUser } from '../api/client'
import { hasInitialData, useSetup } from '../api/setup'

const { Sider, Header, Content } = Layout

const menuItems = [
  { key: '/', icon: <FundOutlined />, label: '选股策略推荐' },
  { key: '/etf', icon: <RiseOutlined />, label: 'ETF 策略' },
  { key: '/limit-up', icon: <StockOutlined />, label: '涨停监测' },
  { key: '/backtest', icon: <ExperimentOutlined />, label: '策略回测' },
  { key: '/status', icon: <DashboardOutlined />, label: '运行状态' },
]

export default function AppLayout({ user, onLogout }: { user: AuthUser; onLogout: () => void }) {
  const navigate = useNavigate()
  const location = useLocation()
  const { isDark, toggle } = useTheme()
  // 个股详情挂在推荐表格的跳转上，不进菜单
  const selected = location.pathname.startsWith('/stocks') ? '/' : location.pathname
  const compact = Grid.useBreakpoint().md === false
  const setup = useSetup(selected !== '/status')
  const progress = setup.data?.initialization
  const data = setup.data?.data
  const initializing = progress?.status === 'running'
  const missing = data && !hasInitialData(data)

  return (
    <Layout style={{ minHeight: '100vh', position: 'relative', zIndex: 1 }}>
      {/* 氛围光效背景 */}
      <div className="ambient-glow glow-1" />
      <div className="ambient-glow glow-2" />
      <div className="ambient-glow glow-3" />

      <Sider width={208} collapsed={compact} collapsedWidth={56} theme="dark">
        <div style={{ padding: compact ? '22px 0 14px' : '22px 24px 14px', textAlign: compact ? 'center' : undefined }}>
          <Typography.Title level={4} style={{ margin: 0, color: 'var(--text)' }}>
            {compact ? 'S' : 'Stocker'}
          </Typography.Title>
          {!compact && <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            A 股量化面板 · 多策略
          </Typography.Text>}
        </div>
        <Menu
          mode="inline"
          selectedKeys={[selected]}
          items={menuItems}
          onClick={({ key }) => navigate(key)}
          style={{ borderInlineEnd: 'none', background: 'transparent', paddingTop: 8 }}
        />
      </Sider>
      <Layout>
        <Header
          className="glass-header"
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'flex-end',
            paddingInline: 24,
            height: 56,
            lineHeight: '56px',
          }}
        >
          {!compact && <Tag color={isDark ? 'purple' : 'geekblue'} bordered={false}>
            个人版 · 仅作研究参考
          </Tag>}
          <Typography.Text ellipsis>{user.username}</Typography.Text>
          <Button type="text" onClick={onLogout}>退出登录</Button>
          <Tooltip title={isDark ? '切换到浅色模式' : '切换到深色模式'}>
            <Button
              type="text"
              aria-label="切换主题"
              icon={isDark ? <SunOutlined /> : <MoonOutlined />}
              onClick={toggle}
              style={{ marginLeft: 8, fontSize: 16 }}
            />
          </Tooltip>
        </Header>
        <Content style={{ padding: compact ? 12 : 24, position: 'relative', minWidth: 0 }}>
          {selected !== '/status' && (initializing || missing) && (
            <Alert type="info" showIcon style={{ marginBottom: 16, flexWrap: 'wrap', gap: 8 }}
              message={initializing ? '正在初始化数据' : !data?.stocks ? '首次使用，请先初始化数据' : '基础行情或财报尚未备齐'}
              description={initializing ? '数据会陆续显示，完成后可查看正式推荐的生成条件。' : '在「运行状态」一键下载股票、指数、ETF 行情和财务数据。无需先配置 Token。'}
              action={<Button type="primary" onClick={() => navigate('/status')}>{initializing ? '查看进度' : '前往初始化'}</Button>} />
          )}
          <Outlet context={data} />
        </Content>
      </Layout>
    </Layout>
  )
}
