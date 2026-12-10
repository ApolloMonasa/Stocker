// app://stocker → gateway 的转发：渲染进程只认识一个稳定源（localStorage、路由都挂在它上面），
// 后端端口每次启动随机分配，对页面完全透明。
import { protocol, session } from 'electron'
import { sleep } from './proc'

export const APP_SCHEME = 'app'
export const APP_HOST = 'stocker'
export const APP_ORIGIN = `${APP_SCHEME}://${APP_HOST}`

// 页面只加载同源资源；style 需要 unsafe-inline（AntD 的 cssinjs 在运行时注入 <style>，React 写行内样式）
const CONTENT_SECURITY_POLICY = [
  "default-src 'self'",
  "script-src 'self'",
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data: blob:",
  "font-src 'self' data:",
  "connect-src 'self'",
  "worker-src 'self' blob:",
  "object-src 'none'",
  "base-uri 'self'",
  "form-action 'self'",
].join('; ')

/** 必须在 app ready 之前调用。 */
export function registerAppScheme(): void {
  protocol.registerSchemesAsPrivileged([
    {
      scheme: APP_SCHEME,
      privileges: { standard: true, secure: true, supportFetchAPI: true, corsEnabled: true, stream: true, codeCache: true },
    },
  ])
}

/** 转发用的独立会话：直连、不走系统代理，避免本机代理软件拦下发往 127.0.0.1 的请求。 */
function gatewaySession() {
  const ses = session.fromPartition('persist:stocker-gateway', { cache: false })
  void ses.setProxy({ mode: 'direct' })
  return ses
}

/**
 * 停后端之前调用：断开页面到 gateway 的全部连接。
 * Chromium 会预留"已连接但还没发请求"的备用连接，而 Go 的 http.Server.Shutdown 会一直等这种连接，
 * 不断开的话 gateway 要到 5 秒关停超时才退出——关掉应用后马上重开会撞上还没释放的单实例锁。
 */
export async function closeGatewayConnections(): Promise<void> {
  // 这一步只是加速退出，不能让它卡住退出流程
  await Promise.race([gatewaySession().closeAllConnections(), sleep(1000)])
}

export function installAppProtocol(target: () => string | null): void {
  const ses = gatewaySession()
  protocol.handle(APP_SCHEME, async (request: Request): Promise<Response> => {
    const base = target()
    if (base === null) return new Response('后台服务尚未就绪', { status: 503, headers: { 'content-type': 'text/plain; charset=utf-8' } })

    const url = new URL(request.url)
    if (url.host !== APP_HOST) return new Response('not found', { status: 404 })

    const headers = new Headers(request.headers)
    const origin = headers.get('origin')
    if ((origin && origin !== APP_ORIGIN) || headers.get('sec-fetch-site') === 'cross-site') {
      return new Response('请求来源未获允许', { status: 403 })
    }
    // 这些头描述的是渲染进程到主进程这一跳，转发时由会话按新目标重新生成
    for (const name of ['host', 'connection', 'content-length', 'referer', 'cookie', 'authorization']) headers.delete(name)
    const init: RequestInit = { method: request.method, headers, credentials: 'include', redirect: 'error' }
    if (request.method !== 'GET' && request.method !== 'HEAD') init.body = await request.arrayBuffer()

    const response = await ses.fetch(base + url.pathname + url.search, init)
    // Cookie 留在该实例的主进程网络分区，页面只收到业务响应。
    if (url.pathname.startsWith('/api/v1/auth/') && request.method === 'POST') await ses.cookies.flushStore()
    return withSecurityPolicy(response)
  })
}

function withSecurityPolicy(response: Response): Response {
  const headers = new Headers(response.headers)
  headers.delete('set-cookie')
  if (headers.get('content-type')?.includes('text/html')) headers.set('content-security-policy', CONTENT_SECURITY_POLICY)
  return new Response(response.body, { status: response.status, statusText: response.statusText, headers })
}
