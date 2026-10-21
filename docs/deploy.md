# 云部署指南

单机部署（1 台云服务器即可跑全栈），约 2C4G 起步（全量回填期间内存峰值 ~1.5G）。

## 前置

- 服务器安装 podman（或 docker）+ podman-compose（或 docker compose 插件）
- 一台 2C4G 起步的云服务器即可（全量回填期间内存峰值 ~1.5G）
- 如需域名访问：一个域名 + 第 6 节的反向代理（推荐）；数据库**不要**对公网开放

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
vim .env   # 必改：POSTGRES_PASSWORD、ADMIN_TOKEN；按需：BARS_SOURCE、TUSHARE_TOKEN、GATEWAY_BIND

# 4. 起全栈（postgres + market-data + strategy + gateway）
#    默认只绑 127.0.0.1:8080（配合第 6 节反向代理）；
#    不套反代直接公网访问时，在 .env 设 GATEWAY_BIND=0.0.0.0 并开放安全组 8080
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d

# 5. 健康检查（应返回两个内部服务 ok）
curl http://127.0.0.1:8080/healthz
```

## 冷启动（首次数据回填）

浏览器打开 `http://<服务器IP>:8080` → 「运行状态」页：

1. **同步指数**（生成交易日历，~1 分钟）
2. **增量同步**（首次即全量回填：约 5900 只 × 5 年日线，BARS_SOURCE=tencent 时约 2~3 小时；断点续抓，中断重触发即可）
3. **同步财务**（全市场约 20~30 分钟）
4. **运行策略** → 生成本周推荐

之后由服务内定时任务自动维护：
- 交易日 17:00 增量同步行情与指数
- 周五 18:00 生成周度推荐
- 交易日 18:00 更新推荐绩效

## 日常运维

```bash
# 查看日志
podman logs -f stocker-gateway-1        # 或 docker compose -f ... logs -f gateway

# 数据库备份（建议 crontab 每日执行）
podman exec stocker-postgres-1 pg_dump -U stocker stocker | gzip > backup-$(date +%F).sql.gz

# 升级版本
git pull && podman build -f backend/deploy/Dockerfile -t stocker:latest . \
  && podman-compose -f backend/deploy/docker-compose.prod.yml up -d
```

## 注意

- `BARS_SOURCE`：默认 `eastmoney`；若服务器访问东财 K 线主机（push2his）不通（EOF/超时），改为 `tencent`。两者口径一致（后复权因子推导），切换只影响抓取源，已入库数据无需处理。
- 东财/腾讯均为免费公开接口，请保持默认 4 QPS 限速，避免高频请求导致 IP 被封。
- 迁移在服务启动时自动执行（内嵌 SQL，幂等）。
- ML 模型存档写在容器内 `data/models/`（随容器重建丢失）——模型每周自动重训，丢失无碍；介意可给 strategy 服务挂一个小卷。

## 6. 反向代理到自有域名（Nginx + HTTPS）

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

### 管理令牌

公网部署**务必**在 `.env` 设置 `ADMIN_TOKEN=<随机长串>`（`openssl rand -hex 32`）。
设置后 `/api/v1/admin/*`（手动同步/运行策略）需携带 `X-Admin-Token` 头——
在面板「运行状态」页右上角的"管理令牌"输入框填入一次即可（浏览器本地保存）。
查询类接口（推荐/行情/回测/组合优化）不需要令牌。
