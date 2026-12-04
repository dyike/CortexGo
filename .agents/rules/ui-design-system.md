---
description: CortexGo 原生桌面 UI 设计规范（色彩、布局、图标、AI 对话、零弹跳与隐私交互约束）
---

# CortexGo UI Design System & Interaction Rules

修改 `internal/ui/`、`internal/app/` 或 `main.go` 时，必须严格遵守以下沉淀的设计规范：

## 1. 色彩与主题（Obsidian Charcoal & Crisp Light）
- **拒绝冷蓝底色**：暗色主题统一使用中性曜石炭黑（`Bg #141416`、`Surface #1B1B1E`、`Subtle #26262A`）+ 超细 `1px` 发丝线（`rgba(255,255,255,0.07)`）；亮色主题使用极简中性白灰（`Bg #FAFAFB`、`Surface #FFFFFF`、`Subtle #F1F1F4`）。
- **选中态必须一眼可辨**：禁止选中态与背景几乎同色。暗色 `Highlight` 使用通透蓝灰半透明（`#4F8EF7` ~22% alpha）+ 亮天蓝 `PrimaryText`（`#7AB3FF`）；亮色 `Highlight` 使用淡蓝（`#2563EB` ~13% alpha）+ 钴蓝 `PrimaryText`（`#1D4ED8`）。
- **深浅主题双高对比**：所有图标与按钮文字必须显式适配暗色与亮色模式（例如空态发送按钮用 `Bg(theme.Subtle)` + `Color(theme.Text)`，严禁 `Bg(theme.Text)` 配 `Color(theme.OnColor)` 导致深色模式下白底白字）。

## 2. 布局原则：消灭「框套框」与圆角统一
- **发丝线平分栏**：多栏工作区（如 AI 会话栏 + 聊天区）优先采用全铺平分栏 + `1px` `theme.Border` 分割线，不要层层嵌套圆角边框卡片。
- **几何风格统一**：同一弹窗或页面内的分组、导航与控件保持一致的圆角（`RadiusMd`）与层级（内嵌浅底 `Bg(theme.Bg)` + 组内 `1px` 分割线），避免方角与圆角混用、有框与无框割裂。
- **紧凑留白**：外边距与栏间距保持克制（`10dp`~`14dp`），不留过宽的死白边。

## 3. 零弹跳与布局稳定
- **状态切换 0px 晃动**：
  - 按钮加载态（如「刷新」）必须固定宽度并配合 `.Loading(bool)`，严禁通过改长文案（「刷新」→「刷新中…」）撑开工具栏。
  - 隐私隐藏模式切换（`⌘⇧H`）必须**原位脱敏**（保留完全一致的行结构与固定高度，将敏感数字替换为 `****`），绝不允许整块折叠/展开导致画面上下弹跳。

## 4. 图标规范（严禁出现「口口」豆腐块）
- **禁用生僻 Unicode / Emoji 当图标**：禁止在 UI 中直接写 `🔒`、`⚠`、`▸`、`▾`、`↑`、`■`、`↵`、`⟳` 等依赖系统字体的符号。
- **统一使用 Keel 内置矢量图标**：全部改用 `kit.Icon(kit.IconLock / IconWarning / IconChevronUp / IconChevronDown / IconChevronRight / IconClose / IconSettings ...)` 或纯色矢量 `el.Div()`（如圆点、停止方块）。

## 5. AI 投研对话规范（Herdr / Claude Desktop 风格）
- **画布直铺**：AI 回复直接铺在干净画布上，不套外层卡片框；顶部仅显示精简模型短名 + 对话时间（`MM-DD HH:MM`），不展示底层网关名（如 `Magpie`）。
- **用户气泡极简**：气泡下方仅保留时间戳，不堆砌「复制 / 编辑 / 重发」按钮。
- **极简行内折叠**：Thinking 思考过程与 Tool Call 均采用静音单行折叠（`思考过程 >`、`● 调用 中文工具名 >`），不套厚重边框卡片、不堆字数统计；工具名必须映射为中文。
- **原生拖选复制**：用户消息、AI 正文、Thinking 展开区、Tool Call 展开区全部使用 `markdown.Doc` 渲染以支持鼠标拖选 + `⌘C`/`Ctrl+C` 复制；折叠点击事件只绑在标题行，防止拖选正文时误收起。
- **单框内嵌发送按钮**：底部输入框直接使用 `kit.TextArea`，去掉外层多余套框和冗长提示文字；圆形发送/停止按钮通过 `.Suffix(...)` 内嵌在输入框右侧。

## 6. 原生桌面偏好设置与隐私保护
- **窗口内模态设置**：偏好设置以窗口内居中浮层（`kit.Dialog`）弹出，不弹独立系统窗口；同时支持 `⌘,` 快捷键与 macOS 原生应用菜单栏（`CortexGo → 设置…`）。
- **无焦点环 + 即时生效**：使用自定义简洁标题栏与无焦点环关闭按钮（`CloseButton(false)`），所有控件修改即刻持久化（Instant-Apply），不放网页式「保存配置」按钮。
- **敏感持仓默认隐藏**：`PrivacyMode` 默认开启（`true`），隐藏持仓成本、股数、总资产与盈亏金额，随时可按 `⌘⇧H` 或点击标题栏锁图标切换。

## 7. 工程与验证底线
- 保持纯 Go `CGO_ENABLED=0`，后端包严禁导入 `keel` 或 `internal/ui`（`architecture_test.go` 守卫）。
- 每次 UI 改动后执行 `CGO_ENABLED=0 go test .`（含全页面无头渲染 `TestAppHeadlessRenderAllPages`）与 `CGO_ENABLED=0 go build` 验证。
