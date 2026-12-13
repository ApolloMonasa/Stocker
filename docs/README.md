# 文档索引

`docs/` 只放项目自身的文档；课程交付物（立项、汇报、报告）在 [course/](course/README.md)，不在这里。`course/` 里只有清单入了库，交付物本身与最终报告的生成脚本（`course/report-build/`）都只在本机。

## 技术文档

| 文档 | 内容 | 什么时候看 |
|---|---|---|
| [getting-started.md](getting-started.md) | 首次登录、一键初始化、获取和配置 Tushare Token、失败后继续 | 第一次使用、缺少行情或每日指标 |
| [data-conventions.md](data-conventions.md) | 数据口径约定：复权因子、财务公告日对齐、撮合与推荐口径、交易日历、数据源与限频、股票池、社区策略规则与长样本实测结论 | 改任何涉及价格、财报、撮合、调仓调度的逻辑之前 |
| [deploy.md](deploy.md) | 云部署：构建镜像、冷启动回填、日常运维、反向代理、会话与服务凭据 | 部署或升级服务器 |
| [desktop.md](desktop.md) | 桌面版（Electron）：目录、构建、运行时行为、打包防呆、CI | 改 `desktop/` 或出安装包 |
| [auth.md](auth.md) | 统一登录：账号、会话、服务身份、升级与验收 | 改 `gateway/auth.go` 或排查登录问题 |

根目录的 [README.md](../README.md) 是项目概览与快速开始；[AGENTS.md](../AGENTS.md) 是给 AI 助手看的工作区说明（架构边界、构建命令、踩过的坑），改代码前应先读。

## 设计图（diagrams/）

| 文件 | 内容 |
|---|---|
| `diagrams/stocker-tree.png`（源文件 `.excalidraw`） | 系统功能结构树：网关、行情数据、策略引擎、前端界面。v1.0.0 时期绘制，未含桌面版、ETF 策略与涨停监测 |
| `diagrams/neutralize-flow.png`（源文件 `.excalidraw`） | 因子中性化的数据流；实现见 `backend/internal/strategy/neutralize.go` |

`.excalidraw` 文件可用 [Excalidraw](https://excalidraw.com/) 打开编辑。

## 回测图（backtest-figs/）

社区策略离线调研时的回测图与明细表（`backtest-results*.csv`），由 [data-conventions.md](data-conventions.md) 第 8 节引用。其中的数字是离线脚本的口径（不扣费、按开盘价照买照卖），与产品内按可成交性撮合的回测结果不同，对比时以文档里的说明为准。
