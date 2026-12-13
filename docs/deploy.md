# 云部署指南

单机部署（1 台云服务器即可跑全栈），约 2C4G 起步（全量回填期间内存峰值 ~1.5G）。

## 前置

- 服务器安装 podman（或 docker）+ podman-compose（或 docker compose 插件）
- 一台 2C4G 起步的云服务器即可（全量回填期间内存峰值 ~1.5G）
- 如需域名访问：一个域名 + 下文「反向代理」一节的做法（推荐）；数据库**不要**对公网开放

## 步骤

```bash
# 1. 拷贝仓库到服务器（或 git clone 后替换镜像源）
cd Stocker

# 2. 构建镜像（国内网络已配置 daocloud/goproxy.cn/npmmirror 加速）
podman build -f backend/deploy/Dockerfile -t stocker:latest .
#   海外或网络畅通的服务器可换官方源：--build-arg REGISTRY_MIRROR=library
#   daocloud 不通时可换：--build-arg REGISTRY_MIRROR=docker.1ms.run/library

# 3. 生产环境变量
cp .env.example .env
vim .env   # 必改：POSTGRES_PASSWORD；按需：BARS_SOURCE、TUSHARE_TOKEN、GATEWAY_BIND

# 4. 起全栈（postgres + market-data + strategy + gateway）
#    默认只绑 127.0.0.1:8080（配合下文「反向代理」一节）；
#    公网入口使用 HTTPS，compose 默认给会话 Cookie 设置 Secure。
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d

# 5. 健康检查（应返回 {"status":"ok"}）
curl http://127.0.0.1:8080/healthz
```

## 冷启动（首次数据回填）

通过 HTTPS 打开面板，注册或登录后进入「运行状态」页，点击 **一键初始化**。系统先获取股票和指数、建立日历并刷新 ETF，随后回填股票日线、财务，按权限获取每日指标，最后检查是否能生成正式推荐。可以关闭浏览器。服务器重启后点「继续初始化」，已入库的数据会保留。

Tushare 可选，见 [获取与配置图解](getting-started.md)。页面保存的 Token 存在行情服务的独立卷 `stocker-providers`，数据库仅记录是否启用。保护好该卷，删除卷会丢失页面配置。所有已登录账号均可管理页面配置，开放自助注册的服务请仅向可信用户开放。

要由部署方管理凭证，在根目录的 `.env` 设置 `TUSHARE_TOKEN`，用下面的命令更新容器。该设置优先，页面只能验证，不能改写。只有行情服务需要该变量。

```bash
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d --force-recreate market-data
```

之后由服务内定时任务自动维护：
- 交易日 17:00 增量同步行情与指数
- 每日指标（需 `TUSHARE_TOKEN`）：每半小时检查一次，在接口额度内先补最新交易日的截面、再补历史决策日
- 财务指标：每天 10:30 / 15:30 / 21:30（`FINANCIAL_SYNC_CRON`）检查一次，最近一次成功同步超过 30 天（`FINANCIAL_SYNC_DAYS`）才重新抓取
- 每周最后一个交易日 18:00 生成周度推荐（行情在 18:00 前没同步完的话，20:00、22:00 再各试一次）
- 交易日 18:00 更新推荐绩效

## 日常运维

```bash
# 查看日志
podman logs -f stocker-gateway-1        # 或 docker compose -f ... logs -f gateway

# 数据库备份（建议 crontab 每日执行）
podman exec stocker-postgres-1 pg_dump -U stocker stocker | gzip > backup-$(date +%F).sql.gz

# 升级版本前备份数据库，使用相同的环境文件一起更新三个服务和网页。
git pull && podman build -f backend/deploy/Dockerfile -t stocker:latest . \
  && podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d
```

## 注意

- `BARS_SOURCE` 默认 `auto`（东财→腾讯→新浪自动故障转移），也可指定首选源。
  没配 `TUSHARE_TOKEN` 时复权因子由各数据源的后复权价推导，各家基准不一致，中途换源会把同一只股票前后的因子拼坏
  （配了 token 后增量同步按日补全并按昨收链式重算，不受换源影响），详见 `docs/data-conventions.md`。
- 东财/腾讯均为免费公开接口，请保持默认的每秒 3 次请求上限或调低限速，避免高频请求导致 IP 被封。
- 迁移在服务启动时自动执行（内嵌 SQL，幂等）。
- ML 模型存档写在容器内 `data/models/`（随容器重建丢失）——模型每周自动重训，丢失无碍；介意可给 strategy 服务挂一个小卷。

## 反向代理到自有域名（Nginx + HTTPS）

面板前后端同源（gateway 托管前端静态文件），反代只需把域名指到 gateway 一个端口，**无需任何 CORS 配置**。

```bash
# 1. DNS：把 stocker.example.com 的 A 记录指到服务器公网 IP

# 2. 安装 nginx 与 certbot
sudo apt install -y nginx certbot python3-certbot-nginx   # Debian/Ubuntu 示例

# 3. 放置配置（先按注释把 example.com 换成你的域名）
sudo cp backend/deploy/nginx.conf.example /etc/nginx/sites-available/stocker.conf
sudo vim /etc/nginx/sites-available/stocker.conf
sudo ln -s /etc/nginx/sites-available/stocker.conf /etc/nginx/sites-enabled/
sudo nginx -t && sudo systemctl reload nginx

# 4. 签发证书（首次：先用 80 端口纯代理验证可达，再签）
sudo certbot --nginx -d stocker.example.com
sudo systemctl reload nginx

# 5. 安全组只开 80/443；确认 8080 未对公网开放（默认绑定 127.0.0.1，无需动作）
```

证书自动续期 certbot 已配好 systemd timer。Caddy 用户更简单：`stocker.example.com { reverse_proxy 127.0.0.1:8080 }` 两行即可（HTTPS 自动）。

示例配置里带了对登录 / 注册接口的限流（每个 IP 每秒 2 次、突发 5 次，超出的返回 503）：网关自身没有限流与验证码（见 [auth.md](auth.md)），
换成别的反代时也要自己加上；套了 CDN 时注意按真实 IP 而不是 CDN 节点的地址计数。

### 统一登录

首次启动时，init-pki 为本实例生成双向 TLS 凭据。三个常驻容器分别只读挂载自己的身份卷。网关接受 HTTPS 反向代理后的同源写请求，代理需保留原始 Host。只在本机测试纯 HTTP 时设置 `SESSION_COOKIE_SECURE=false`。

所有注册账号均可执行全局同步与策略重算。升级后用原账号重新登录一次。备份、恢复及会话说明见 [统一登录](auth.md)。
