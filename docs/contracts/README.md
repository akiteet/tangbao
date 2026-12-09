# 运行时契约

| 数据或操作 | 负责模块 | 调用方应遵守的约定 |
| --- | --- | --- |
| 包子会话日志 | `internal/sessionlog` | 以持久化消息标识关联回复、用量和工具活动。 |
| 模型请求 | `internal/provider` 与 `internal/provider/transport` | 模型选择包含供应商标识。由传输层应用该账号的端点、凭据和协议。 |
| 引擎会话 | `internal/tangma`、`internal/acphost` | 分别负责本地模型循环和外部 ACP 子进程的启动、取消与释放。 |
| 桌面事件 | `internal/events` | 用会话标识分发带类型的事件，使用运行标识区分同一会话中的并行任务。 |
| 工具状态 | `internal/events` | 使用协议映射后的工具状态。相同调用的后续更新使用同一个调用标识。 |
| 工具结果 | `agent` | 保持工具调用及对应结果的关系，以便后续轮次重放。 |

入口、HTTP 请求位置和模块依赖通过 `internal/archtest` 的仓库测试检查。
