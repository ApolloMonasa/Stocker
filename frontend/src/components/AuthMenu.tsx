// 顶栏账号区：未登录显示「登录 / 注册」，登录后显示用户名与退出。
// 注册 = 用户名 + 密码直接写库（无验证码，课程设计口径）；注册成功即登录。
import { useEffect, useState } from 'react'
import { Avatar, Button, Dropdown, Form, Input, Modal, Tabs, App } from 'antd'
import { LoginOutlined, LogoutOutlined, UserAddOutlined, UserOutlined } from '@ant-design/icons'
import {
  clearAuth,
  getAuthUser,
  login,
  register,
  type AuthUser,
} from '../api/client'

interface FormValues {
  username: string
  password: string
}

export default function AuthMenu() {
  const { message } = App.useApp()
  const [user, setUser] = useState<AuthUser | null>(null)
  const [open, setOpen] = useState(false)
  const [mode, setMode] = useState<'login' | 'register'>('login')
  const [submitting, setSubmitting] = useState(false)
  const [form] = Form.useForm<FormValues>()

  // 启动时恢复登录态
  useEffect(() => {
    setUser(getAuthUser())
  }, [])

  const submit = async (values: FormValues) => {
    setSubmitting(true)
    try {
      const u =
        mode === 'register'
          ? await register(values.username, values.password)
          : await login(values.username, values.password)
      setUser(u)
      setOpen(false)
      form.resetFields()
      message.success(
        mode === 'register' ? `注册成功，欢迎 ${u.username}` : `欢迎回来，${u.username}`,
      )
    } catch (e: unknown) {
      const msg =
        (e as { response?: { data?: { message?: string } } })?.response?.data?.message ??
        (e as Error)?.message ??
        '请求失败'
      message.error(msg)
    } finally {
      setSubmitting(false)
    }
  }

  const logout = () => {
    clearAuth()
    setUser(null)
    message.success('已退出登录')
  }

  if (user) {
    return (
      <Dropdown
        menu={{
          items: [
            { key: 'logout', icon: <LogoutOutlined />, label: '退出登录', onClick: logout },
          ],
        }}
      >
        <Button type="text" style={{ marginLeft: 8 }}>
          <Avatar size={20} style={{ marginRight: 6, background: 'var(--accent, #4d6bfe)' }}>
            {user.username.slice(0, 1).toUpperCase()}
          </Avatar>
          {user.username}
        </Button>
      </Dropdown>
    )
  }

  return (
    <>
      <Button
        type="primary"
        ghost
        icon={<LoginOutlined />}
        style={{ marginLeft: 8 }}
        onClick={() => {
          setMode('login')
          setOpen(true)
        }}
      >
        登录
      </Button>
      <Button
        type="text"
        icon={<UserAddOutlined />}
        style={{ marginLeft: 4 }}
        onClick={() => {
          setMode('register')
          setOpen(true)
        }}
      >
        注册
      </Button>

      <Modal
        title={
          <span>
            <UserOutlined style={{ marginRight: 8 }} />
            Stocker 账号
          </span>
        }
        open={open}
        onCancel={() => setOpen(false)}
        footer={null}
        destroyOnHidden
        width={400}
      >
        <Tabs
          activeKey={mode}
          onChange={(k) => setMode(k as 'login' | 'register')}
          items={[
            { key: 'login', label: '登录' },
            { key: 'register', label: '注册' },
          ]}
        />
        <Form form={form} layout="vertical" onFinish={submit} preserve={false}>
          <Form.Item
            name="username"
            label="用户名"
            rules={[
              { required: true, message: '请输入用户名' },
              { min: 2, max: 32, message: '2~32 个字符' },
              {
                pattern: /^[\u4e00-\u9fa5A-Za-z0-9_]+$/,
                message: '仅支持中英文、数字与下划线',
              },
            ]}
          >
            <Input placeholder="用户名" autoComplete="username" autoFocus />
          </Form.Item>
          <Form.Item
            name="password"
            label="密码"
            rules={[
              { required: true, message: '请输入密码' },
              { min: 6, message: '至少 6 个字符' },
            ]}
          >
            <Input.Password placeholder="密码" autoComplete={mode === 'login' ? 'current-password' : 'new-password'} />
          </Form.Item>
          <Button type="primary" htmlType="submit" block loading={submitting}>
            {mode === 'login' ? '登录' : '注册并登录'}
          </Button>
        </Form>
      </Modal>
    </>
  )
}
