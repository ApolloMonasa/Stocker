# 云部署指南

单机部署（1 台云服务器即可跑全栈），约 2C4G 起步（全量回填期间内存峰值 ~1.5G）。

## 前置

- 服务器安装 podman（或 docker）+ podman-compose（或 docker compose 插件）
- 开放安全组端口：`8080`（面板）；数据库**不要**对公网开放
- 建议套一层 Caddy/Nginx 做 HTTPS（本系统自身不结束 TLS，属预留的运维加固项）

## 步骤

```bash
# 1. 拷贝仓库到服务器（或 git clone 后替换镜像源）
cd Stocker

# 2. 构建镜像（国内网络已配置 daocloud/goproxy.cn/npmmirror 加速）
podman build -f backend/deploy/Dockerfile -t stocker:latest .

# 3. 生产环境变量
cp .env.example .env
vim .env   # 至少改 POSTGRES_PASSWORD；按需改 BARS_SOURCE

# 4. 起全栈（postgres + market-data + strategy + gateway）
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d

# 5. 健康检查（应返回两个内部服务 ok）
curl http://localhost:8080/healthz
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
