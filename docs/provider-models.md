# 模型来源与思考强度

模型选择同时记录供应商账号 ID 和模型 ID。同名模型可以来自不同账号，发送请求时使用所选来源的配置。设置面板允许管理每个来源的模型列表、上下文窗口、最大输出和图像能力。

推理档位由 `internal/provider/reasoning.go` 根据协议与模型实际能力确定：GPT / Codex 系列提供 `low` / `medium` / `high` / `xhigh`（不含 `minimal`），Claude 系列提供 `low` / `medium` / `high` / `max`，Gemini 3 Flash 提供 `minimal` / `low` / `medium` / `high`，Gemini Pro 提供 `low` / `medium` / `high`；不支持推理档位的模型（如非推理模型或未选择模型时）不显示思考强度选项。菜单中的 Default 表示使用模型默认行为。包子的设置保存在其人设中，对下一次模型请求生效。

供应商配置与账号解析见 `internal/provider`，端点、认证以及各协议的事件解析见 `internal/provider/transport`。
