# CortexGo

纯 Go 编写的原生跨平台桌面股票投研与模拟交易终端：

- **纯 Go 零 cgo (`CGO_ENABLED=0`)**：基于 [Keel](https://github.com/dyike/keel) 绘制原生桌面界面（无 WebView、无 JS、休市低功耗）与 `modernc.org/sqlite` 本地持久化。
- **统一 OpenAI Responses API**：投研对话、多空辩论与 AI 直播间共用同一套 `/v1/responses` 配置，兼容 OpenAI 官方 API 与本地 [Magpie](https://github.com/dyike/magpie) 网关自动发现及模型拉取。
- **多市场免费行情与指标**：内置 A 股 / 港股 / 美股 / ETF 实时行情、分时、多周期复权 K 线、拼音首字母搜索、板块资金流与基本面工具。
- **AI 美股模拟直播间（$100 碎股实盘）**：接入长桥证券（Longbridge OpenAPI）实时盘口与 5m K 线，每根 5m 收盘流式输出交易员独白与六维决策雷达；内置 NYSE 交易时段与节假日日历（休市自动打烊停流、开盘恢复）、盘口倒挂/宽价差/决策期反向滑点保护、单票仓位上限、日内回撤熔断（禁开新仓仍允许平仓）、一键手动平仓及全链路成交溯源。
- **监控预警与模拟风控**：支持价格/技术信号预警、飞书/钉钉 Webhook 推送、策略回测、组合归因与隐私脱敏模式（默认隐藏敏感持仓与盈亏）。

## 快速运行

```bash
CGO_ENABLED=0 go run .
```

测试与构建：

```bash
go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go build -o cortexgo .
```

## 常用配置与环境变量

可在应用内按 `⌘,`（或点击左下角「偏好设置」）即时配置，也支持以下环境变量自动加载：

- **AI（OpenAI Responses API / Magpie）**：`OPENAI_BASE_URL`、`OPENAI_API_KEY`、`OPENAI_MODEL`（或 `MAGPIE_BASE_URL` / `MAGPIE_ADDR` / `MAGPIE_API_KEY`）
- **长桥证券（AI 直播间实时美股行情）**：`LONGPORT_APP_KEY`、`LONGPORT_APP_SECRET`、`LONGPORT_ACCESS_TOKEN`

## 快捷键

- `⌘K` / `Ctrl+K`：全局搜索股票与导航
- `⌘1` ~ `⌘7`：切换 自选看板 / K线分析 / 市场资金 / AI 投研 / 监控复盘 / 模拟风控 / AI 直播间
- `⌘,`：打开偏好设置
- `⌘⇧H`：切换隐私保护模式（原位脱敏持仓与盈亏）
