// 用户目录初始化与机密信息：首次运行生成数据库口令，并写一份带注释的配置模板。
import crypto from 'node:crypto'
import fs from 'node:fs/promises'
import { dataDir, envFile, logsDir, pgDataDir, runDir, secretsFile } from './paths'

interface Secrets {
  /** 内嵌 PostgreSQL 的超级用户口令（只监听本机回环，仍启用 scram-sha-256 认证） */
  pgPassword: string
}

const random = (bytes: number) => crypto.randomBytes(bytes).toString('hex')

export async function readSecrets(): Promise<Secrets> {
  let current: Partial<Secrets> = {}
  try {
    current = JSON.parse(await fs.readFile(secretsFile(), 'utf8')) as Partial<Secrets>
  } catch {
    current = {}
  }
  const secrets: Secrets = {
    pgPassword: current.pgPassword || random(16),
  }
  if (secrets.pgPassword !== current.pgPassword) {
    await fs.writeFile(secretsFile(), JSON.stringify(secrets, null, 2) + '\n', { mode: 0o600 })
  }
  return secrets
}

// 配置模板：Go 服务从工作目录读 .env（godotenv），而应用注入的环境变量（数据库、端口等）优先级更高，
// 所以用户只需要在这里改可选参数，不会与自动分配的值冲突。
const envTemplate = `# Stocker 桌面版用户配置。修改后重启应用生效。
# 数据库、服务端口由应用自动分配，无需配置；这里只放可选参数，含义与服务器部署的 .env 相同。

# 行情 K 线数据源：eastmoney | tencent | sina | auto（东财 → 腾讯 → 新浪，自动故障转移）。
# 首次回填要连续请求几个小时，单一数据源一旦限流整段回填就会停摆，所以默认用 auto。
BARS_SOURCE=auto

# 对外部行情接口的每秒请求数上限。回填期间宁慢勿封：被数据源封 IP 后要数小时才恢复。
RATE_LIMIT_RPS=3

# Tushare 可选。推荐登录后在「运行状态 → 配置 Tushare」按图示操作，保存即可生效。
# 手动方式：登录 https://tushare.pro/ → 个人中心 → 账号与 TOKEN → 复制。
# 删除下一行开头的 # 和空格，将自己的 Token 粘贴到等号后，保存后重启后台服务。
# 本文件配置优先于页面设置。请勿分享凭证。每日指标等接口权限以个人账号为准。
# TUSHARE_TOKEN=
`

export async function ensureUserFiles(): Promise<void> {
  for (const dir of [dataDir(), logsDir(), pgDataDir(), runDir()]) {
    await fs.mkdir(dir, { recursive: true })
  }
  await readSecrets()
  // 已存在的配置不覆盖；用独占创建（wx）避免并发实例互相覆盖
  await fs.writeFile(envFile(), envTemplate, { flag: 'wx', mode: 0o600 }).catch((err: NodeJS.ErrnoException) => {
    if (err.code !== 'EEXIST') throw err
  })
  // 旧版本可能把模板写成了 0644，这里收紧权限（失败不影响运行）
  await fs.chmod(envFile(), 0o600).catch(() => undefined)
}
