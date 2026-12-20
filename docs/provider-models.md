# 模型来源与思考强度

模型选择同时记录供应商账号 ID 和模型 ID。同名模型可以来自不同账号，发送请求时使用所选来源的配置。设置面板允许管理每个来源的模型列表、上下文窗口、最大输出和图像能力。

推理档位由 `internal/provider/reasoning.go` 按三级策略确定（仅基于模型自身能力，不按线协议一刀切）：
1. **显式 API 声明**：当模型 metadata 提供 `reasoningEfforts` 时优先使用。
2. **已知模型表**：
   - `gpt-6*`、`gpt-5.2`–`gpt-5.5`、`*-codex`（不含 `mini`/`nano`）：`low` / `medium` / `high` / `xhigh`
   - `gpt-5`、`gpt-5-mini`、`gpt-5-nano`、`gpt-5-2025*`：`minimal` / `low` / `medium` / `high`
   - 其他 GPT-5/6 与 `o1`/`o3`/`o4` 系列：`low` / `medium` / `high`
   - `claude-opus-4-6`/`4.6` 至 `4-9`/`4.9`、`claude-opus-5`/`6`：`low` / `medium` / `high` / `max`
   - 其他 Claude 推理模型（`3-7`/`3.7`、`sonnet-4/5`、`opus-4`、`haiku-4/5`、`claude-4/5`）：`low` / `medium` / `high`
   - `gemini-3*` 中的 `flash` 模型：`minimal` / `low` / `medium` / `high`
   - `gemini-2.5*`、非 flash `gemini-3*`、`gemini-4*`、`grok-3-mini`/`grok-4` 及含 `thinking`/`reasoner`/`-r1`/`r1`/`qwq` 标记的模型：`low` / `medium` / `high`
   - 已知非推理模型（如 `gpt-4o`、`gpt-4.1`、`gpt-3.5`、`claude-3-5-*`、`deepseek-chat`、语音/向量/生图模型等）或未选择模型时不显示思考强度选项。
3. **未知自定义模型兜底**：提供最小通用档位 `Default` / `Low` / `Medium` / `High`。

菜单中的 Default 表示使用模型默认行为。伙伴的设置保存在其人设中，对下一次模型请求生效。

供应商配置与账号解析见 `internal/provider`，端点、认证以及各协议的事件解析见 `internal/provider/transport`。
