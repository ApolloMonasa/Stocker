import { useState } from 'react'
import { App, Button, Card, Form, Input, Tabs } from 'antd'
import { authenticate, type AuthUser } from '../api/client'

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
    <main style={{ minHeight: '100vh', display: 'grid', placeItems: 'center', padding: 16 }}>
      <Card title="Stocker · A 股量化面板" style={{ width: 'min(100%, 390px)' }}>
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
      </Card>
    </main>
  )
}
