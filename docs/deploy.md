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
vim .env   # 必改：POSTGRES_PASSWORD、ADMIN_TOKEN、AUTH_SECRET；按需：BARS_SOURCE、TUSHARE_TOKEN、GATEWAY_BIND

# 4. 起全栈（postgres + market-data + strategy + gateway）
#    默认只绑 127.0.0.1:8080（配合下文「反向代理」一节）；
#    不套反代直接公网访问时，在 .env 设 GATEWAY_BIND=0.0.0.0 并开放安全组 8080
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d

# 5. 健康检查（应返回两个内部服务 ok）
curl http://127.0.0.1:8080/healthz
```

## 冷启动（首次数据回填）

浏览器打开 `http://<服务器IP>:8080` → 「运行状态」页：

1. **同步股票列表**（全市场股票基础信息；后面的行情、财务同步都以它为范围，新库跳过这一步只会"处理 0 只"）
2. **同步指数**（生成交易日历，~1 分钟；ETF 标的池的日线也在这一步刷新，ETF 类策略需要它）
3. **增量同步**（首次即全量回填：约 5900 只 × 5 年日线，BARS_SOURCE=tencent 时约 2~3 小时；断点续抓，中断重触发即可）
4. **同步财务**（全市场约 40 分钟：每只股票抓近 28 个季度的指标，期数由 `FINANCIAL_PERIODS` 调整）
5. **运行策略** → 生成本周推荐

红利 / 小市值 / 高增长策略依赖每日指标（股息率 / 市值），不用在这里手动同步：配置 `TUSHARE_TOKEN` 后由定时任务逐日补齐。
该接口免费档每天只有 5 次额度，五年范围内的历史决策日要两个月左右才补完，在此之前这几类策略只能回测已有截面的区间。

之后由服务内定时任务自动维护：
- 交易日 17:00 增量同步行情与指数
- 每日指标（需 `TUSHARE_TOKEN`）：每半小时检查一次，在接口额度内先补最新交易日的截面、再补历史决策日
- 财务指标：每天 10:30 / 15:30 / 21:30（`FINANCIAL_SYNC_CRON`）检查一次，最近一次成功同步超过 30 天（`FINANCIAL_SYNC_DAYS`）才重新抓取
- 周五 18:00 生成周度推荐（行情在 18:00 前没同步完的话，20:00、22:00 再各试一次）
- 交易日 18:00 更新推荐绩效

## 日常运维

```bash
# 查看日志
podman logs -f stocker-gateway-1        # 或 docker compose -f ... logs -f gateway

# 数据库备份（建议 crontab 每日执行）
podman exec stocker-postgres-1 pg_dump -U stocker stocker | gzip > backup-$(date +%F).sql.gz

# 升级版本（--env-file 不能省：要与首次启动的命令保持一致，否则 .env 里的 ADMIN_TOKEN / AUTH_SECRET
#             可能不会传进容器，管理接口就失去了令牌保护）
git pull && podman build -f backend/deploy/Dockerfile -t stocker:latest . \
  && podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d
```

## 注意

- `BARS_SOURCE`：代码默认 `eastmoney`；`.env.example` 推荐 `auto`（东财→腾讯→新浪自动故障转移），也可固定为 `tencent` / `sina`。
  没配 `TUSHARE_TOKEN` 时复权因子由各数据源的后复权价推导，各家基准不一致，中途换源会把同一只股票前后的因子拼坏
  （配了 token 后增量同步按日补全并按昨收链式重算，不受换源影响），详见 `docs/data-conventions.md`。
- 东财/腾讯均为免费公开接口，请保持默认 4 QPS 限速，避免高频请求导致 IP 被封。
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

### 管理令牌与登录密钥

公网部署**务必**在 `.env` 设置这两项，缺一项都有实际风险：

- `ADMIN_TOKEN=<随机长串>`（`openssl rand -hex 32`）：`/api/v1/admin/*`（手动同步 / 运行策略）的管理令牌。
  设置后这些接口需携带 `X-Admin-Token` 头——在面板「运行状态」页右上角的"管理令牌"输入框填入一次即可（浏览器本地保存）。
  查询类接口（推荐/行情/回测/组合优化）不需要令牌；留空则管理接口对所有人开放。
- `AUTH_SECRET=<强随机串>`：登录令牌（`/api/v1/auth/*`）的 HMAC 签名密钥，设计与使用方式见 `docs/auth.md`。
  留空时沿用代码里的开发默认值，知道该值的人可以伪造任意账号的登录令牌；修改后已登录的用户需要重新登录。
