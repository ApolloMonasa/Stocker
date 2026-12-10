import { Button, Layout, Menu, Tag, Tooltip, Typography } from 'antd'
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

  return (
    <Layout style={{ minHeight: '100vh', position: 'relative', zIndex: 1 }}>
      {/* 氛围光效背景 */}
      <div className="ambient-glow glow-1" />
      <div className="ambient-glow glow-2" />
      <div className="ambient-glow glow-3" />

      <Sider width={208} theme="dark">
        <div style={{ padding: '22px 24px 14px' }}>
          <Typography.Title level={4} style={{ margin: 0, color: 'var(--text)' }}>
            Stocker
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 12 }}>
            A 股量化面板 · 多策略
          </Typography.Text>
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
          <Tag color={isDark ? 'purple' : 'geekblue'} bordered={false}>
            个人版 · 仅作研究参考
          </Tag>
          <Typography.Text>{user.username}</Typography.Text>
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
        <Content style={{ padding: 24, position: 'relative' }}>
          <Outlet />
        </Content>
      </Layout>
    </Layout>
  )
}
