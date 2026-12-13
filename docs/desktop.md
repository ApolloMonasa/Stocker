# 桌面版（Electron）

把现有的三个 Go 服务、前端静态文件和一份内嵌 PostgreSQL 打成一个桌面应用，用户装好即用，不需要自己装数据库或配端口。
后端代码与服务器部署完全相同，只是进程改由桌面应用拉起并监管。

```
Stocker（Electron 主进程，负责监管下面所有子进程）
 ├─ 窗口加载 app://stocker ──主进程转发──▶ gateway（HTTP，127.0.0.1:随机端口）
 │                                          ├─ 托管前端静态文件 resources/web
 │                                          └─ gRPC ──▶ market-data / strategy（127.0.0.1:随机端口）
 ├─ postgresql：initdb / pg_ctl / postgres（内嵌 PostgreSQL 18.4）
 │     数据目录 <userData>/pgdata，只监听 127.0.0.1:随机端口，不开 Unix socket
 └─ Go 服务以 <userData> 为工作目录：读 .env，ML 模型写到 data/models/
```

## 目录

```
desktop/
  package.json          只有开发依赖（electron、electron-builder、typescript）；运行时零 npm 依赖
  electron-builder.yml  打包配置：Windows NSIS / Linux deb+rpm / macOS zip+dmg
  .npmrc                国内镜像（Electron 与 electron-builder 的二进制包）
  tsconfig.json
  build/                icon.svg（图标源文件）、entitlements.mac.plist、THIRD-PARTY-NOTICES.txt
  src/main/             主进程
    main.ts             入口：单实例、窗口、启动页、退出清理、首次运行引导、冒烟模式
    backend.ts          编排：PostgreSQL → 三个服务 → 健康检查；给服务注入环境变量
    postgres.ts         内嵌 PostgreSQL 的 initdb / start / stop / 孤儿进程回收
    services.ts         Go 服务子进程：日志落盘、优雅退出、回收上次遗留的进程
    proxy.ts            app://stocker → gateway 的转发（独立会话、直连、附加 CSP）
    settings.ts         首次运行生成数据库口令与 .env 配置模板
    smoke.ts            --smoke-report 冒烟模式（CI 与打包后验证）
    splash.html         启动页（启动中 / 启动失败两种状态）
  src/preload/          contextBridge 暴露给页面的一小组桌面能力
  scripts/
    dist.mjs            打包编排：图标 → 前端 → 后端资源 → 主进程 → electron-builder → 校验和
    prepare-backend.mjs 交叉编译 Go 服务；下载并裁剪内嵌 PostgreSQL 到 resources/<platform>-<arch>/
    prepare-web.mjs     构建前端并复制到 resources/web/
    fetch-vcredist.mjs  取出 Windows 版 PostgreSQL 需要的 VC++ 运行库
    icons.mjs           由 icon.svg 生成 png / ico / icns（栅格化借助 Electron）
    after-pack.cjs      electron-builder 钩子：校验后端资源；macOS 无证书时做 ad-hoc 签名
    verify-mac.mjs      macOS 产物的静态校验（非 Mac 主机上打包时用）
    smoke.mjs           冒烟测试：真实拉起应用走完启动流程并断言退出后无残留
    check-interactions.mjs   验证 Token 弹窗、切换主题与从后台恢复后的点击响应
  resources/            （构建期生成，不入库）<platform>-<arch>/{bin,pg}、web/、build-info.json
  release/              （构建期生成，不入库）安装包与 SHA256SUMS
```

## 构建

前置：Go（见 `backend/go.mod`）、Node.js 22+。首次构建会从 npm 镜像下载各平台的 Electron 和内嵌 PostgreSQL，
缓存在 `desktop/.cache/` 与 `~/.cache/electron*`。

```bash
make desktop            # 当前平台的全部安装包 → desktop/release/
make desktop-all        # Windows + Linux + macOS
make desktop-win        # 只出 Windows 安装包（见下文"在 Linux 上出 Windows 安装包"）
```

等价于 `cd desktop && npm ci && npm run dist [all|linux|win|mac]`。反复打包时可加环境变量省时间：
`STOCKER_SKIP_WEB_BUILD=1`（不重新构建前端）、`STOCKER_SKIP_GO=1`（不重新交叉编译 Go）、
`STOCKER_SKIP_PREPARE=1`（跳过全部资源准备）。

### 产物

| 平台 | 产物 | 说明 |
|---|---|---|
| Windows x64 | `Stocker-Setup-<版本>.exe` | NSIS 安装向导，可选安装目录，按当前用户安装（不需要管理员）；已内置 VC++ 运行库 |
| Linux x64 / arm64 | `Stocker-<版本>-amd64.deb`、`-arm64.deb`、`-x86_64.rpm`、`-aarch64.rpm` | 安装到 `/opt/Stocker`，应用菜单里归在「Finance」分类 |
| macOS arm64 / x64 | `Stocker-<版本>-arm64-mac.zip`、`-x64-mac.zip`；在 Mac 上构建时另有 `.dmg` | 解压得到 `Stocker.app` |

`release/SHA256SUMS` 汇总当前目录下全部安装包的校验和；分平台分开构建时，先出的产物会保留并一起计入。

### 在 Linux 上出 Windows 安装包

NSIS 的卸载程序需要在 wine 里执行一次才能生成。electron-builder 自带的 wine 工具包（`wine@1.0.1`）缺少
PE 内置库、无法启动，所以 `make desktop-win` 把 electron-builder 放进官方构建镜像里跑：

```bash
make desktop-win        # 需要 podman 或 docker；默认镜像 docker.m.daocloud.io/electronuserland/builder:wine（约 4.8 GB）
```

- 换镜像：`make desktop-win WINE_BUILDER_IMAGE=electronuserland/builder:wine`；用 docker：`STOCKER_CONTAINER_RUNTIME=docker`。
- 容器以当前用户身份运行，产物归属不变；SELinux 主机（Fedora 等）上脚本自动加 `--security-opt label=disable`，
  不会给整个仓库重新打 SELinux 标签。
- 本机已安装可用的 wine 时，直接 `cd desktop && npm run dist win` 即可，不需要容器。

### 签名与公证（可选）

| 平台 | 用到的环境变量 | 不提供时 |
|---|---|---|
| macOS | `CSC_LINK`（base64 的 .p12）、`CSC_KEY_PASSWORD`；公证再加 `APPLE_ID`、`APPLE_APP_SPECIFIC_PASSWORD`、`APPLE_TEAM_ID` | 在 Mac 上构建：`afterPack` 做 ad-hoc 签名，应用可运行但未受开发者认证 |
| Windows | `WIN_CSC_LINK`、`WIN_CSC_KEY_PASSWORD` | 不签名，SmartScreen 会提示"未知发布者" |

### 在 Linux / Windows 上出 macOS 包的限制

没有 `hdiutil` 出不了 dmg（只出 zip），也没有 `codesign` 无法签名。产物的结构是正确的——`scripts/verify-mac.mjs`
会在打包后校验：全部 Mach-O 文件都是目标架构的单一切片、可执行位齐全、动态库引用都能解析、后端资源属于 macOS。
但**未签名的应用在 macOS 上首次打开需要手动放行**：

```bash
xattr -cr /Applications/Stocker.app
codesign --force --deep --sign - /Applications/Stocker.app   # Apple Silicon 必需
```

要分发给别人时，请用 GitHub Actions 在 macOS 上构建（见下文），可以直接得到签名、公证过的 dmg。

## 运行时行为

### 启动与退出

启动：打开启动页 → `initdb`（仅首次）→ `pg_ctl start` → 拉起 market-data、strategy、gateway → 轮询 `/healthz`
→ 窗口切到 `app://stocker/`。启动失败时停留在启动页，展示原因与处置建议，可「重试」或打开日志目录。

退出（关窗、菜单退出、Ctrl-C 都一样）：先停三个 Go 服务（SIGTERM，8 秒后强杀），再 `pg_ctl stop -m fast` 关库，完成后进程才退出。

### 端口与安全

- PostgreSQL、gateway、两个 gRPC 服务全部只监听 `127.0.0.1` 上的随机端口，不占用开发环境常驻的 5432 / 8080 / 9091 / 9092。
- 数据库启用 scram-sha-256 认证，口令在 `<userData>/secrets.json`（权限 0600），首次运行随机生成。
- 页面只认识 `app://stocker` 这一个源（主题偏好保存在页面源，会话由主进程的持久网络分区保存），所有请求经主进程转发到 gateway；
  转发用独立会话并强制直连，不受系统代理影响。HTML 响应附带只允许同源资源的内容安全策略
  （`script-src 'self'`）——所以前端页面里不能有内联脚本：首帧前恢复主题的脚本放在 `frontend/public/theme-init.js`。
- 渲染进程：`contextIsolation` + `sandbox` 开启，`nodeIntegration` 关闭，只通过 preload 暴露重试、退出、打开目录几个能力；
  不允许导航到别的源，`window.open` 一律拒绝。

### 用户数据

| 平台 | `<userData>` |
|---|---|
| Windows | `%APPDATA%\stocker-desktop` |
| macOS | `~/Library/Application Support/stocker-desktop` |
| Linux | `~/.config/stocker-desktop` |

目录名取自 `desktop/package.json` 的 `name`（文件里没有 `productName`，Electron 就用 `name`）；开发态和安装后的版本共用同一个目录。

```
<userData>/
  .env           用户配置（首次运行生成模板）：BARS_SOURCE、RATE_LIMIT_RPS、TUSHARE_TOKEN …
  data/providers/tushare.token   通过页面配置的可选行情凭证（仅本机，勿分享）
  secrets.json   本实例的数据库口令
  pgdata/        PostgreSQL 数据目录
  data/models/   ML 模型存档
  logs/          desktop.log（主进程）、<服务名>.log、postgresql.log；上一轮的日志保留为 .prev.log
  run/           运行期文件（服务 pid）
```

菜单「数据」里有打开数据目录、打开配置文件、打开日志目录、重启后台服务。配置项与 `.env.example` 同义，
修改后重启应用生效；数据库连接与端口由应用分配，不能也不需要在 `.env` 里改（应用注入的环境变量优先于 `.env`）。

生成的模板默认启用 `BARS_SOURCE=auto`（东财 → 腾讯 → 新浪自动故障转移）和 `RATE_LIMIT_RPS=3`：首次回填要连续请求
几个小时，单一数据源一旦限流整段回填就会停摆。需要 Tushare 时优先在「运行状态」里配置，保存后即时生效。
也可以在 `.env` 设置 `TUSHARE_TOKEN`，再从「数据」菜单重启后台服务。该设置优先于页面配置。两种方式都不会把凭证打进安装包。

**备份**：关闭应用后复制整个 `pgdata/` 目录即可（冷备份）。应用运行期间也可以用 `pg_dump` 逻辑备份：
连接 `127.0.0.1`、库名 `postgres`、用户 `stocker`，端口见 `logs/desktop.log` 里 `postgres started` 一行，口令在 `secrets.json`。

### 时区

调度与日期口径全系统固定为北京时间，不随操作系统时区变化：应用给后端服务注入 `TZ=Asia/Shanghai` 和
`TZ_NAME=Asia/Shanghai`，PostgreSQL 设 `timezone` / `log_timezone`。`TZ_NAME` 是后端为此新增的环境变量
（`config.ApplyTimezone`），因为 Go 在 Windows 上不读 `TZ`；后端还内嵌了 IANA 时区库（`pkg/config` 导入 `time/tzdata`），Windows 上没有系统时区库也能解析。

### 异常恢复

- **主进程被强杀或崩溃**（macOS 强制退出、任务管理器结束进程等）：Go 服务、PostgreSQL 会成为孤儿进程继续运行。
  下次启动时自动回收——先核对命令行确实指向本应用的目录再终止（`run/services.json` 记录了上一轮的服务 pid），
  PostgreSQL 则通过数据目录里的 `postmaster.pid` 识别并正常关闭后重启。类 Unix 上顺带清理遗留的 Chromium 辅助进程。
- **某个服务意外退出**：弹窗提示，可选「重启后台服务」（整套后端重启，数据不丢）。
- 应用是单实例的：重复启动只会把已有窗口带到前台（数据目录不能被两个实例共用）。关掉后马上重开时，
  如果上一个进程还在收尾，新实例会等它退出（最多约 12 秒）再启动，不会出现"点了没反应"。

### 首次运行

首次启动请在这台电脑上注册并登录，打开「运行状态」点「一键初始化」。系统自动获取股票、指数、ETF、行情与财报，最后按正式决策日检查多因子推荐。
首次下载可能需要数小时，请保持应用开启。意外退出后可回到原页点「继续初始化」。详情见 [首次使用与配置图解](getting-started.md)。

「红利低波选股」「高股息」「小市值」「高增长」等策略需要 Tushare 的每日指标权限。在「运行状态 → 配置 Tushare」可以查看获取路径并验证。
验证使用普通日线，不占用每日指标额度。历史决策日要等应用开着时逐步补齐，此前这几类策略只能回测已有数据覆盖的区间。
配了 token 之后增量同步会改走按日补全市场行情（每天约 2 次请求，快得多），并把复权因子按昨收重算。
「运行状态」页的「每日指标」按钮只保证最新截面（已有就不调用），「补指标历史」按钮受同样的限频约束，通常一次只能补一个决策日，
不必反复点。

配了 token 还有一个不那么显眼的好处：「同步指数」会把交易日历向后延伸到明年年底（Tushare 的 `trade_cal`，每次同步最多调一次）。
"今天是不是本周 / 本月最后一个交易日"要靠未来的开休市安排才能判断——没配 token 时周度策略只在周五自动生成
（节前最后一个交易日若是周一至周四会漏掉），月度策略只在"当月只剩周末"的日子生成；手动运行周度策略也遵循同一判断。已确认决策日、但定时运行时行情尚未到齐的，可在本周行情同步完成后点「运行策略」补上。

## 数据来源与限频

- 股票列表优先使用已配置的 Tushare（`stock_basic`）。未配置或接口不可用时，自动尝试东财行情主机和数据中心的备用名单。
  若两者都不可用，初始化仍会单独准备指数与 ETF。网络恢复后点「继续初始化」。
- 东财行情主机会按 IP 限流甚至封禁，表现是连接建立后立即被断开（日志里是 `EOF`），通常数小时后恢复。
  没配 `TUSHARE_TOKEN` 时，股票列表和财务同步只有东财这一个来源。
- Tushare 的 `stock_basic` 按小时限次（低积分档每小时 1 次），超次后要等下一个小时。
- Stocker 对 `daily_basic`（每日指标）默认限制为**间隔至少 61 分钟、滚动 24 小时最多 5 次**，拒绝的调用同样计数；
  当天数据在交易日 15:00~17:00 之间发布。所以它是"滴灌"的：每半小时检查一次，先保证最新交易日的截面，再用富余的额度补一个历史决策日，
  额度或间隔不够时不等待、不重试，运行记录里写明下次可调用时间。5 年约 290 个决策日，按每天 4~5 个要两个月左右；
  **应用关着的时候不会补**，想快一些就多开着应用（每小时才允许调用一次，一天开满 5 小时左右才能用完当天的额度）。
- ETF 行情走腾讯，不需要 token。
- 同步失败的原因会写进运行记录的明细，「运行状态」页直接显示；多个来源都失败时，每家的原因都带来源名拼在一起，
  完整内容在 `logs/market-data.log` 的 `sync failed` 一行里。

## 与服务器部署的差异

- 定时任务（交易日 17:00 增量同步、每天 09:20~23:50 每半小时一次的每日指标滴灌、交易日 18:00 / 20:00 / 22:00 推荐生成与 18:00 绩效跟踪）只在应用运行时触发。
  错过的任务在「运行状态」页手动触发即可。
- 退出会中断进行中的同步任务；回填支持断点续抓，重新触发即可。
- 业务数据存放在内嵌实例自带的 `postgres` 库里（实例由应用独占，不再单独建库）；服务器部署用的是 `stocker` 库。
- 首次使用在本机注册。所有业务与管理接口都要求登录。网关端口变化后会话仍可沿用，退出或满 30 天须重新登录。

## 测试

```bash
cd desktop
node scripts/smoke.mjs                               # 开发态：electron .
node scripts/smoke.mjs --app release/linux-unpacked/Stocker   # 打包后的可执行文件
```

冒烟测试会真实拉起应用两次：第一次用全新数据目录（走 initdb），第二次复用数据目录；断言页面渲染出导航菜单、
`/healthz` 通过、策略注册表（`/api/v1/strategies`）在空库上也已写入全部策略（不少于 28 个）、控制台无报错、
退出后没有遗留进程、`postmaster.pid` 与服务 pid 文件已清理。
第一次启动实测注册、退出和重新登录。脚本通过打包所用的 Go 工具链与 pg_ctl 在独立测试库中准备回测行情，第二次启动核对同一账号，断开页面到网关的业务请求并恢复，检查持仓数和重新运行后的收益。可用 `STOCKER_SMOKE_EVIDENCE_DIR` 指定两次 JSON 报告的保存位置。
应用侧的实现是 `--smoke-report=<文件>`（配合 `--user-data-dir=<目录>`），导出 JSON 报告与截图后以 0 / 1 退出。
Linux 无显示环境加 `STOCKER_SMOKE_HEADLESS=1`。

**桌面交互验收**使用 Playwright 驱动已打包的程序。先在 `desktop/` 执行 `npm ci`，再运行
`node scripts/check-interactions.mjs --app release/linux-unpacked/Stocker --rounds 21 --gap 15 --output /tmp/stocker-ui.json`。
脚本在临时目录注册账号，先用占位配置测试「验证并替换」。确认框完全消失后按 Esc 应能关闭弹窗，原配置保持不变。
再移除占位配置，分别用鼠标和回车提交格式错误的示例，检查直接按 Esc 能关闭弹窗、重新打开时输入和报错都已清空。无需真实 Token。
随后每轮切换主题、打开和关闭弹窗，轮间等待 15 秒，中途隐藏并恢复窗口。候选包每次点击的反馈均须小于 1 秒。
报告中 `paint` 为 Chromium Event Timing 记录的点击到下一次绘制的毫秒数，未上报的短事件用点击后两帧的耗时 `frame` 估计。
另用 `settled` 记录点击到界面状态切换后两帧的总耗时。关闭时按帧检查输入框是否已销毁，包含退出动画。
这些操作验证本地界面响应，不包含联网下载或回测计算时间。

冒烟测试只覆盖启动后的两三秒（它自己就在那时退出），不能代替"应用长时间运行"的验证。2026-12-08 在无显示模式下
不带冒烟参数启动发布版时发现：页面加载后主进程会弹"首次运行引导"的原生对话框，没有显示服务时 Chromium 直接中止主进程
（SIGTRAP），数据库和三个服务原样留在后台；冒烟测试因为跳过了对话框、又赶在崩溃之前退出，一直没撞上。真实显示环境
（Wayland、X11）下对话框正常，应用稳定。现在的处理：Linux 上没有显示服务（`--ozone-platform=headless`，或既没有
`DISPLAY` 也没有 `WAYLAND_DISPLAY`）时不弹原生对话框，只记日志，首次运行的标记也留到有显示时再写。同一轮还发现首页
"首帧前恢复主题"的内联脚本被内容安全策略（`script-src 'self'`）拦截，已改为外置的同源脚本 `theme-init.js`；
冒烟测试相应地改为从窗口创建起就收集控制台的报错与警告，这类拦截会让它失败。

要验证应用能长时间运行，在真实显示环境下启动打包后的可执行文件（直接作为当前 shell 的子进程启动，
`$!` 才是应用主进程），跑一会儿再 `kill -TERM`：日志里应当依次出现 `shutdown started`、三个服务以退出码 0 退出、
`postgres stopped`、`shutdown complete`，`run/services.json` 与 `pgdata/postmaster.pid` 被清理，`coredumpctl list`
没有新记录。2026-12-08 用 v1.1.3 的 deb 在 Wayland 下这样验证过：把开发库的备份恢复进内嵌数据库后，
对应用自己的网关跑 `scripts/accept-strategies.py`，28 个策略全部出结果。

v1.1.0 交付时的验证范围（如实说明；v1.1.0 新增社区选股 / ETF / 涨停监测策略、每日指标与 ETF 复权因子）：

| 平台 | 已验证 | 未验证 |
|---|---|---|
| Linux x64 | 打包后的应用冒烟测试（Fedora 45）：全新数据目录走 initdb、迁移跑到 0008、三个服务 `/healthz` 通过、策略注册表 28 个（选股 16 / ETF 11 / 事件 1）、控制台无报错、二次启动复用数据目录、退出后无遗留进程；解包目录里的后端二进制与前端静态文件确认为最新代码 | 在真实发行版上 `rpm -i` / `apt install` 的安装、卸载过程（v1.0.2 时在 Fedora 44 验证过 rpm 解包后的安装布局） |
| Linux arm64 | deb 与 rpm 已构建，包内后端含最新代码 | 运行 |
| macOS | 两个架构的 zip 通过静态校验（各 39 个 Mach-O 架构一致、动态库引用与资源齐全），包内后端含最新代码 | 在 macOS 上实际运行（含签名放行步骤） |
| Windows | 安装包结构与载荷：解出 `app-64.7z`，三个服务 exe、前端、`app.asar` 均为最新代码 | NSIS 安装向导、Electron 窗口在真实 Windows 上的表现；本次没有在 wine 下重跑完整启动流程（v1.0.2 时验证过） |

另核对了安装包内不含本机的 `.env` 与 `TUSHARE_TOKEN`。

## CI

`.github/workflows/desktop.yml` 在三个平台的原生环境里构建（Windows runner 出安装包不需要 wine）、对打包后的
可执行文件跑冒烟测试并上传产物。Windows x64 从 NSIS 安装目录启动，macOS arm64 和 x64 分别从对应 DMG 复制出的应用启动，Linux x64 从打包目录启动。
手动运行 `desktop.yml` 时可给 `mac_reference` 填入带有 Tushare 配置界面的正式版标签（如 `v1.3.0`）。
两台 Mac 会在各自的同一台机器上先后验收对照版和候选版，每版运行 21 轮。下载 `acceptance-mac-<架构>` 中的
`reference.json` 和 `candidate.json` 对比按键结果、各轮耗时和最慢一次点击。留空时跳过这组长测。
推送 `v*` 标签时创建 GitHub Release 并附上全部安装包与 `SHA256SUMS`。
签名与公证通过仓库 Secrets 提供（见上文"签名与公证"），不提供时产物不带签名。

`.github/workflows/ci.yml` 是另一条流水线：每次推送与合并请求时检查后端格式（gofmt）、go vet、staticcheck、单元测试，
以及前端构建与桌面版主进程的类型检查，与 `make check` 的内容一致；连库测试也一并运行（带一个空的 PostgreSQL）。

`desktop.yml` 在 2026-12-07 首次于 GitHub 上实跑通过（此前只在本地打包）：三个平台各自在原生 runner 上构建，
并对打包后的可执行文件跑冒烟测试——Windows x64（约 5 分钟）、Linux x64（无显示模式，含 arm64 交叉构建，约 8 分钟）、
macOS arm64（约 7 分钟）全部通过。Linux arm64 与 macOS Intel 的包是交叉构建的，包内容经 afterPack 校验，但没有实际运行；
冒烟测试用的是解包目录里的可执行文件，不经过 NSIS 安装向导与 dmg 挂载。头两轮实跑暴露并修复了四处问题，都只在 CI 环境出现：
Linux runner 上 Electron 因没有可用的 SUID 沙箱一启动就中止（生成图标时）、Windows 上直接 spawn `npm` 找不到 `npm.cmd`、
runner 标签 `macos-14` 已下线、未配置 Secrets 时注入的空 `CSC_LINK` 被 electron-builder 当成证书路径。

v1.1.3 于 2026-12-08 经这条流水线首次发布（[Release](https://github.com/ApolloMonasa/Stocker/releases/tag/v1.1.3)）：
9 个安装包（Windows 安装程序，deb / rpm / zip / dmg 各两个架构）加 `SHA256SUMS`。首次发布时 Release 任务失败过一次：
它原先按"每个平台的产物各占一个子目录"去合并校验和，而 `download-artifact` 开了 `merge-multiple` 后是把产物平铺在同一个
目录里的（各平台自带的 `SHA256SUMS` 同名、互相覆盖）；现在由 Release 任务对着即将上传的安装包重新计算校验和。

## 发版步骤

1. 改 `desktop/package.json` 与 `package-lock.json` 里的版本号（锁文件只改根包的那两处），在 `CHANGELOG.md` 里把"未发布"一节归入新版本。
2. 提交并推送 `main`。
3. 打带说明的标签并推送：`git tag -a vX.Y.Z -m "…" && git push origin vX.Y.Z`。`desktop.yml` 随即在三个平台构建、
   冒烟测试并创建 Release（说明由 GitHub 按自上个标签以来的提交生成，可用 `gh release edit --notes-file` 补充要点）。
4. `gh run watch` 等流水线结束，`gh release view` 核对安装包与 `SHA256SUMS`。

标签指向的提交里必须带着工作流的最新修正：标签打错时 `git tag -f` 之后 `git push --force origin refs/tags/vX.Y.Z`，
只对还没有人下载过的标签这样做。

## 打包防呆

- electron-builder 对不存在的资源目录只会静默跳过，宏 `${platform}` 取的还是**构建机**的平台。
  因此后端资源按目标平台分开写在 `mac` / `win` / `linux` 配置里，并且 `afterPack` 钩子会校验安装包里的
  Go 服务与 PostgreSQL 确实是目标平台、目标架构的可执行文件，不对就让构建失败。
- 内嵌 PostgreSQL 不是原样照搬 npm 发行包：`prepare-backend.mjs` 从 `initdb` / `pg_ctl` / `postgres` 出发求
  动态库依赖闭包（自己解析 ELF / Mach-O / PE），按"被引用的名字"落盘，去掉符号链接、静态库、全部扩展模块
  （只留 initdb 阶段必需的 plpgsql 与 dict_snowball）和翻译、文档；macOS 的通用二进制按目标架构抽出切片。
  发行包的 sha512 固定在脚本里，镜像内容被替换会直接报错。
