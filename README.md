<p align="center">
  <img src="logo.png" width="180" alt="糖包 Tangbao Logo" />
</p>

<h1 align="center">糖包 (Tangbao)</h1>

<p align="center">
  基于纯 Go 与 <strong>MyGo</strong> 原生 GPU 界面框架构建的本地优先 AI 伙伴（包子）与多引擎代码工作区桌面端
</p>

<p align="center">
  <a href="https://github.com/akiteet/tangbao/releases/latest">下载安装包</a> ·
  <a href="ARCHITECTURE.md">桌面架构</a> ·
  <a href="docs/USAGE.md">使用指南</a> ·
  <a href="docs/provider-models.md">模型与思考强度</a> ·
  <a href="docs/contracts/README.md">模块契约</a> ·
  <a href="LICENSE">MIT License</a>
</p>

---

## 宣传片

<p align="center">
  <a href="https://github.com/akiteet/tangbao/raw/main/docs/media/tangbao-promo.mp4">
    <img src="docs/media/tangbao-promo-preview.webp" width="100%" alt="糖包 Tangbao 宣传片预览" />
  </a>
  <br />
  <sub>32 秒官方宣传片：MyGo 纯 Go 原生极速启动 → 多包子群组协作唤起 ADE → 调度 8 大真实编程引擎与原生终端 → 轻量单核收束。<br />点击画面或下载观看 <a href="docs/media/tangbao-promo.mp4"><strong>完整 1080p 有声宣传片（MP4）</strong></a>。</sub>
</p>

---

## 简介

**糖包（Tangbao）** 是一款面向个人创作者与开发者的本地优先原生桌面应用，由内置 AI 主角「糖包」领衔，将**个性化 AI 伙伴（包子）**、**多包子群组协作**与**集成终端/多编程引擎的 ADE 代码工作区**融为一体。

借助内置的 **MyGo** 原生界面引擎与 Go 语言运行时，糖包摆脱了传统 Electron / WebView 桌面套壳的资源开销，在保持极低内存与 CPU 占用的同时，提供响应迅捷的原生交互体验与安全可控的本地数据管理。

---

## 核心优势：为什么选择 MyGo 原生框架

糖包依托随源码维护的 [`third_party/mygo`](third_party/mygo) 构建，桌面 UI 与应用宿主（`adapters/nativeui` + `main_nativeui.go`）在架构上具备以下特点：

- **纯 Go 原生 GPU 绘制，零 WebView / 零 HTML & JS 开销**：界面完全由 Go（`mygo/ui`）编写并直接由 MyGo 在 GPU 上渲染，不内嵌浏览器内核或前端运行时，冷启动更快、窗口切换跟手、常驻内存更低。
- **Pure Go, No CGO（`CGO_ENABLED=0`）**：无需依赖 CGO 即可完成编译构建，同时原生内置 Go 模型与工具调用循环（见 [桌面架构](ARCHITECTURE.md)），无需额外分发 Node 运行时或 sidecar 进程。
- **完备的原生桌面交互能力**：内置 Flexbox / Grid 布局、系统输入法（IME）兼容、虚拟化长列表、SVG 图标、流畅动画与无窗视图单元测试；集成系统主题同步、剪贴板/文件拖拽以及签名增量自动更新（`updater`）。
- **单一轻量二进制交付**：核心主程序编译为简洁的原生可执行文件，配合 Ghostty VT 终端动态库实现高性能终端体验。

---

## 核心功能

### 1. 个人 AI 伙伴「包子」与持久化记忆
- **独立人设与记忆**：内置主包子「糖包」，并支持创建多个自定义包子。每个包子拥有独立的 `persona.md` 人设、专属 `MEMORY.md` 记忆、权限模式（`permission_mode`）及工作目录范围（`workspace_roots`）。
- **灵活的对话管理**：支持主会话与侧边会话管理、上下文用量与构成查看、附件选择与拖入、生成期间消息追发、刚发出消息的撤回重编辑，以及折叠限高滚动的工具调用与思考过程展示。
- **本地优先存储**：全局用户指令保存于 `USER.md`，原生会话日志由 `internal/sessionlog` 持久化，索引与检索由基于纯 Go SQLite（`modernc.org/sqlite`）的 `internal/indexdb` 与 `internal/memory` 驱动，API 密钥加密存放于 `secrets.bin`。

### 2. 多包子群组协作
- 支持在群组中编排多个包子协同工作（`internal/group`），可自由调整成员顺序与指定主理包子。
- 支持 `@` 提及路由、协作发言规则、回复轮次与预算控制，以及群组共享背景、目标和历史窗口设置。

### 3. 多协议模型接入与思考强度控制
- **按协议解耦供应商**（`internal/provider`、`internal/provider/transport`）：
  - `chat-completions`（OpenAI 兼容接口）
  - `responses`（OpenAI Responses 接口）
  - `messages`（Anthropic Messages 接口）
  - `codex-oauth`（OpenAI Codex 设备码 OAuth 登录或从本机 `auth.json` 导入）
  - `custom`（自定义端点）
- **精细化模型控制**：支持多账号同名模型按来源区分、连接测试与模型列表拉取、上下文窗口与最大输出配置，以及按模型能力自适应的推理思考强度档位。
- **按需视觉补充**：可配置独立的 Vision Model，为纯文本模型按需补充图像理解能力。

### 4. ADE 代码工作区与多编程引擎集成
- **统一项目工作区**（`internal/codedb`、`internal/codehost`）：围绕项目、任务与分屏标签页组织开发流程，支持多窗格分屏、项目文件树与 Git Diff 实时查看。
- **高性能内置终端**：集成 `go-pty` 与 Ghostty VT（`ghostty-vt.dll`），支持在工作区与任务上下文中直接运行项目 Shell 与 CLI 工具。
- **ACP / CLI 外部编码引擎发现与管理**（`internal/acphost`）：同时支持结构化 Chat UI 与原生终端 CLI 两种模式，自动探测并支持管理多种主流编码引擎及自定义引擎：
  - Claude Code、Codex、Antigravity (`agy`)、Gemini CLI
  - OpenCode、Kimi Code、GitHub Copilot、Qoder CLI / QoderCN、CodeBuddy、Pi、Oh My Pi

### 5. 内置原生工具与安全审批
- 提供文件读写/编辑/检索（`read` / `write` / `edit` / `delete` / `move` / `list` / `grep` / `glob`）、Git 状态与差异（`git_status` / `git_diff`）、Shell 命令与后台进程管理、网页检索抓取、图像生成/视觉检查、桌面操作、Skill 加载与 Todo 管理等原生工具（`internal/tools`），并由 `internal/approval` 统一把控执行审批。

---

## 目录结构

```text
tangbao/
├── main_nativeui.go         # 原生桌面主入口，初始化 MyGo 窗口与服务依赖
├── app_bootstrap.go         # 核心服务初始化、主题与热更新配置
├── baozi.go                 # 群组服务与包子轮次调度桥接
├── adapters/nativeui/       # MyGo 原生界面视图、控件、主题与组件库 (cds)
├── agent/                   # Go 语言模型调用、工具循环与方言适配
├── cmd/tangbaod/            # 守护进程入口
├── internal/
│   ├── tangma/              # 包子生命周期、会话、人设与记忆管理
│   ├── group/               # 多包子群组协作、成员路由与轮次控制
│   ├── provider/            # 供应商、OAuth、思考强度与协议传输层
│   ├── acphost/             # 外部 ACP/CLI 编程引擎发现、安装、连接与会话池
│   ├── codehost/ & codedb/  # 代码工作区、项目与任务持久化
│   ├── indexdb/ & memory/   # SQLite 会话索引与记忆检索
│   ├── sessionlog/          # 原生会话日志持久化
│   ├── tools/ & approval/   # 内置原生工具集与权限审批
│   ├── terminal/            # PTY 与 Ghostty VT 终端集成
│   └── archtest/            # 模块边界与架构契约守护测试
├── docs/                    # 使用指南、架构决策记录 (ADR) 与模块契约
├── scripts/                 # 构建、契约检查、冒烟测试与验证脚本
└── third_party/mygo/        # 随源码维护的 MyGo 原生 GUI 框架
```

---

## 快速开始

### 下载安装（Windows x64）

直接从 [GitHub Releases](https://github.com/akiteet/tangbao/releases/latest) 下载最新的 Windows x64 安装包（`tangbao-setup-*-amd64.exe`）。已安装的用户可在应用设置中一键检查并完成签名增量更新。

### 环境要求（从源码构建）
- **Go**: `1.27.3` 及以上（参见 [`go.mod`](go.mod)）
- **Windows 安装包构建**（可选）：PowerShell、`mygo` CLI 与 `7-Zip`（用于校验安装包载荷）

### 从源码运行

```bash
git clone https://github.com/akiteet/tangbao.git
cd tangbao
go run .
```

首次启动后，可在应用内 **设置 → 模型与供应商** 添加 API 供应商或登录 OpenAI Codex 账号，即可开始与「糖包」对话，或在代码工作区检测并启用本地编码引擎。详细操作请参阅 [使用指南](docs/USAGE.md)。

### 开发检查与测试

仓库提供了完整的验证脚本（包括 `gofmt`、`go vet`、全量单元测试与模块契约检查）：

```powershell
# 运行完整验证流水线
./scripts/verify.ps1
```

也可以在仓库根目录手动运行：

```bash
go vet -mod=readonly ./...
go test -mod=readonly ./...
```

### 构建 Windows 原生安装包

```powershell
./scripts/build-native.ps1
```

构建产物位于 `build/windows-amd64/`，包含 `糖包.exe`、`tangbaod.exe`、`ghostty-vt.dll` 及安装程序 `tangbao-setup-*-amd64.exe`（在目录内直接运行 `糖包.exe` 时需保留同目录的 `ghostty-vt.dll`）。

---

## 文档索引

- [桌面架构说明](ARCHITECTURE.md)
- [使用指南](docs/USAGE.md)
- [模型来源与思考强度](docs/provider-models.md)
- [模块运行时契约](docs/contracts/README.md)

---

## 开源协议

糖包自有代码使用 [MIT 许可证](LICENSE)，第三方组件保留各自的许可证。
