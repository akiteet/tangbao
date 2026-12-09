# 糖包桌面架构

桌面程序从 `main_nativeui.go` 创建 MyGo 窗口，并在 `nativeDeps` 中连接应用服务。窗口关闭时，宿主负责取消活动任务和释放服务。桌面控件、事件绑定与工作区视图在 `adapters/nativeui`，共用组件、图标和主题在其 `cds` 子包。仓库根模块通过 `go.mod` 引用随源码维护的 `third_party/mygo`。

## 包子与群组

`internal/tangma` 管理包子、会话生命周期、主任务与旁路请求。`agent` 运行模型和工具循环，`internal/provider` 按账号与模型解析供应商，`internal/provider/transport` 负责协议和流式响应。`internal/group` 管理群组的成员、协作设置、消息路由和轮次。

全局用户指令保存在数据目录的 `USER.md`，每个包子有单独的人设与记忆。原生会话日志由 `internal/sessionlog` 读写。索引与检索见 `internal/indexdb` 和 `internal/memory`。

## 代码工作区

项目、任务和标签的持久化由 `internal/codedb` 管理。桌面入口在进程中创建 `internal/codehost`。外部 Agent 的发现、安装、连接和 ACP 会话属于 `internal/acphost`。Chat 使用结构化消息和事件，CLI 与终端使用 PTY。工作区依任务的工作目录展示终端、文件和 Git 差异。

## 开发与验证

在仓库根目录运行 `go test -mod=readonly ./...` 和 `go vet -mod=readonly ./...`。Windows 桌面构建运行 `./scripts/build-native.ps1`，产物位于 `build/windows-amd64`。脚本同时校验安装包内的桌面程序和 Ghostty 动态库。

[使用指南](docs/USAGE.md) · [模块契约](docs/contracts/README.md)
