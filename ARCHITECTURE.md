# 糖包桌面架构

桌面程序从 `main_nativeui.go` 创建 MyGo 窗口，并在 `nativeDeps` 中连接应用服务。窗口关闭时，宿主负责取消活动任务和释放服务。桌面控件、事件绑定与工作区视图在 `adapters/nativeui`，共用组件、图标和主题在其 `cds` 子包。仓库根模块通过 `go.mod` 的 `replace` 引用外部 MyGo 分支 `github.com/akiteet/mygo`。

## 伙伴与会话

`internal/tangma` 管理伙伴、会话生命周期、主任务与旁路请求。`agent` 运行模型和工具循环，`internal/provider` 按账号与模型解析供应商，`internal/provider/transport` 负责协议和流式响应。

全局用户指令保存在数据目录的 `USER.md`，每个伙伴有单独的人设与记忆。原生会话日志由 `internal/sessionlog` 读写。索引与检索见 `internal/indexdb` 和 `internal/memory`。

## 代码工作区

ADE 代码工作区采用**项目（Project）→ 工作区（Workspace：主目录或独立 Git Worktree）→ 会话（Session：AI 对话 / 引擎 CLI / 本地终端）**三层模型。项目、工作区与会话的持久化由 `internal/codedb` 管理，桌面入口在进程中创建 `internal/codehost`。实时任务态聚合与 Bot 侧卡片投影由 `internal/adeview` 和 `ade_bridge.go` 协同驱动，外部 Agent 的发现、安装、连接和 ACP 会话属于 `internal/acphost`，本地终端与默认 Shell 解析由 `internal/terminal` 管理。Chat 使用结构化消息和事件，CLI 与本地终端使用 PTY；左侧栏仅聚焦项目、工作区与 AI 会话状态，本地终端位于各工作区窗格标签栏与右侧终端面板。工作区依当前工作目录展示终端、文件和 Git 差异。

## 开发与验证

在仓库根目录运行 `go test -mod=readonly ./...` 和 `go vet -mod=readonly ./...`。Windows 桌面构建运行 `./scripts/build-native.ps1`，产物位于 `build/windows-amd64`。脚本同时校验安装包内的桌面程序和 Ghostty 动态库。

[使用指南](docs/USAGE.md) · [模块契约](docs/contracts/README.md) · [ADR 0002](docs/adr/0002-tangma-engine-strategy.md)
