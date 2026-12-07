# 登录与管理令牌

Stocker 里有两件容易混淆、彼此独立的事：

| | 作用 | 是否必须 |
|---|---|---|
| **登录**（`/api/v1/auth/*`） | 识别访问者是谁 | 可选。不登录也能完整使用面板 |
| **管理令牌**（`ADMIN_TOKEN`） | 保护手动同步数据、运行策略等运维接口 | 本地可留空；公网部署必须设置 |

## 1. 注册与登录

| 接口 | 说明 |
|---|---|
| `POST /api/v1/auth/register` | 注册即登录：校验 → 查重 → bcrypt 散列落库 → 签发令牌 |
| `POST /api/v1/auth/login` | 校验口令并签发令牌 |
| `GET /api/v1/auth/me` | 当前登录态；未登录返回默认用户（`user_id=1`，`authenticated=false`） |

- 用户名 2~32 个字符，仅支持中英文、数字与下划线；密码至少 6 个字符、至多 72 字节（bcrypt 的输入上限）。
- 口令用 bcrypt（默认成本）散列后存入 `users.password_hash`，用户名有唯一索引（迁移 `0005_auth`）。
- 登录失败统一返回"用户名或密码错误"，不区分用户名不存在与口令错误；对不存在的用户名也做一次同等开销的 bcrypt 比对，避免用响应时间探测用户名是否注册。
- 无验证码、无邮箱验证（课程设计口径）。

前端顶栏的账号区（`AuthMenu`）提供登录 / 注册 / 退出；令牌与用户信息存在浏览器 `localStorage`，请求层（`api/client.ts`）给每个请求自动加上 `Authorization: Bearer <token>`。

![登录功能架构](diagrams/auth-arch.png)

## 2. 令牌格式

自研的 HMAC-SHA256 签名串，不依赖外部 JWT 库：

```
base64url(userID|过期时间戳) . base64url(HMAC-SHA256(payload, AUTH_SECRET))
```

- 有效期 30 天，到期后需要重新登录。
- 校验时用常数时间比较签名，再检查过期时间；任一步失败都按"未登录"处理，不报错。
- 服务端不保存会话：退出登录只是前端删掉令牌，令牌在到期前始终有效。想让所有已签发的令牌立即失效，只能更换 `AUTH_SECRET`。

![注册、登录与请求鉴权流程](diagrams/auth-flow.png)

## 3. 网关中间件

`authMiddleware` 对 `/api/v1/*` 一律生效，是**可选鉴权**：

1. 先把当前用户设为默认个人用户（`user_id=1`）；
2. 请求头里带有 `Authorization: Bearer <token>` 且令牌有效时，替换成令牌里的用户。

所以未登录、令牌过期、令牌无效三种情况的表现相同——照常使用面板。

## 4. 作用范围（如实说明）

登录目前**只用于识别身份**，不隔离数据：

- 用户标识在网关解析出来后，只用于 `/auth/me` 与 `/meta` 的返回；strategy、market-data 两个服务都不接收 `user_id`。
- 推荐、回测、运行记录等业务数据是全局一份，登录与否看到的内容相同。
- 业务表里的 `user_id` 列（如 `recommendations.user_id`，默认 1）是为多用户预留的，当前没有按它过滤。

要做成真正的多用户系统，需要把 `user_id` 经 gRPC 元数据传到 strategy，并在打分、推荐、绩效各环节按用户落库与过滤。

## 5. 管理令牌

`/api/v1/admin/*`（手动同步、运行策略、更新绩效）由 `adminGuard` 保护：

- `ADMIN_TOKEN` 为空：放行（本地开发的默认状态）。
- 非空：请求须携带 `X-Admin-Token` 头（或 `token` 查询参数）且与配置值一致（常数时间比较），否则返回 401。

在面板「运行状态」页右上角的"管理令牌"输入框填入一次即可，前端把它存在 `localStorage`。查询类接口不需要令牌。

## 6. 密钥配置

| 变量 | 用途 | 默认值 |
|---|---|---|
| `AUTH_SECRET` | 登录令牌的签名密钥 | `stocker-dev-secret-change-me` |
| `ADMIN_TOKEN` | 管理接口令牌 | 空（不保护） |

- **公网部署两项都要改**（`openssl rand -hex 32`）。`AUTH_SECRET` 留着默认值，等于任何人都能伪造任意账号的登录令牌。
- 云部署通过 `.env` + `--env-file` 传给容器，编排文件已把两项都映射到 gateway，步骤见 [deploy.md](deploy.md)。
- 桌面版首次运行时自动生成随机密钥，写入用户数据目录的 `secrets.json` 与 `.env`，用户无感，见 [desktop.md](desktop.md)。

## 7. 已知局限

- 登录接口本身没有限流与验证码，可被用于在线撞库；公网部署靠反向代理层挡住。`backend/deploy/nginx.conf.example`
  已对 `POST /api/v1/auth/login` 与 `/register` 做限流（每个 IP 每秒 2 次、突发 5 次，超出的返回 503），
  换成别的反代（如 Caddy）或自己写 Nginx 配置时别漏掉这一段。
- 令牌无法单独吊销，只能等到期或更换密钥（全体下线）。
- 令牌放在 `localStorage`，页面若有 XSS 即可被读取；生产环境务必使用 HTTPS。
- 不隔离数据（见第 4 节），登录不提供任何访问控制上的差异。

相关代码：`backend/internal/gateway/auth.go`（账号与令牌）、`router.go`（中间件与路由）、`handlers.go` 的 `adminGuard`；单测见 `auth_test.go`（令牌往返、错误密钥、篡改、过期、非法格式与凭证校验）。
