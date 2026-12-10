import { useState } from 'react'
import { App, Button, Form, Input, Tabs } from 'antd'
import { authenticate, type AuthUser } from '../api/client'
import './LoginPage.css'

interface FormValues {
  username: string
  password: string
}

export default function LoginPage({ onLogin }: { onLogin: (u: AuthUser) => void }) {
  const { message } = App.useApp()
  const [mode, setMode] = useState<'login' | 'register'>('login')
  const [submitting, setSubmitting] = useState(false)
  const [form] = Form.useForm<FormValues>()
  async function submit(values: FormValues) {
    setSubmitting(true)
    try {
      onLogin(await authenticate(mode, values.username, values.password))
    } catch (e) {
      message.error((e as { response?: { data?: { message?: string } } }).response?.data?.message ?? '连接失败，请重试')
    } finally {
      setSubmitting(false)
    }
  }
  return (
    <main className="login-page" aria-labelledby="login-title">
      <section className="login-pane">
        <div className="login-content">
          <header className="login-brand">
            <h1 id="login-title">Stocker</h1>
            <p>个人 A 股策略研究台</p>
          </header>
          <Tabs
            aria-label="账号操作"
            activeKey={mode}
            onChange={(k) => setMode(k as 'login' | 'register')}
            items={[
              { key: 'login', label: '登录' },
              { key: 'register', label: '注册' },
            ]}
          />
          <Form form={form} layout="vertical" size="large" requiredMark={false} onFinish={submit} preserve={false}>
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
              <Input placeholder="输入用户名" autoComplete="username" autoFocus={window.matchMedia('(pointer: fine)').matches} />
            </Form.Item>
            <Form.Item
              name="password"
              label="密码"
              rules={[
                { required: true, message: '请输入密码' },
                { min: 6, message: '至少 6 个字符' },
              ]}
            >
              <Input.Password
                placeholder={mode === 'login' ? '输入密码' : '设置密码（至少 6 个字符）'}
                autoComplete={mode === 'login' ? 'current-password' : 'new-password'}
              />
            </Form.Item>
            <Button type="primary" htmlType="submit" block loading={submitting}>
              {mode === 'login' ? '登录' : '注册并登录'}
            </Button>
          </Form>
          <p className="login-note">
            {mode === 'login' ? '登录状态保留 30 天' : '账号仅用于当前 Stocker 实例'}
          </p>
        </div>
      </section>
    </main>
  )
}
