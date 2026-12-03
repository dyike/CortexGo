# CortexGo

纯 Go 编写的原生桌面股票投研终端（`go-stock` 轻量现代平替）：

- **纯 Go 零 cgo (`CGO_ENABLED=0`)**：基于 [Keel](https://github.com/dyike/keel) 绘制原生跨平台桌面界面（无 WebView、无 JS、空载 0% CPU）与 `modernc.org/sqlite` 本地存储。
- **支持 Magpie 网关与 DeepSeek 直连**：基于 [openmodu/modu](https://github.com/openmodu/modu) 驱动 Agent Loop、增量流式渲染与多智能体多空辩论；支持自动发现本地 Magpie 网关并动态拉取模型/路由组，也支持直连 DeepSeek 官方 API。
- **免费公开行情数据源**：开箱即用支持 A 股 / 港股 / 美股 / ETF 实时行情、分时、多周期复权 K 线与拼音首字母搜索。

## 快速运行

```bash
CGO_ENABLED=0 go run .
```

测试与构建：

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go build -o cortexgo .
```
