package resources

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const adeCollaborationPrompt = "关于 ADE 协作工具（ade_*）：ADE 采用「项目（Project）→ 工作区（Workspace/Task）→ 会话（Session，含 Chat / CLI / Shell）」结构。" +
	"Bot-ADE 链路仅用于在用户明确要求调度、派发、控制或监控 ADE 编程会话时，通过 `ade_overview` / `ade_inspect` 查看项目与会话状态，或在明确授权后通过 `ade_create_task`（在指定项目新建工作区及初始会话）、`ade_send`（仅向 Chat 类型会话发送指令）、`ade_stop`（停止会话进程）与 `ade_verify`（在工作区运行验证命令）进行协作，绝不是用来转包偷懒的。" +
	"对于用户发起的问答、调研、分析、方案讨论或你自身可直接完成的任务，必须亲自完成，不得甩锅给 ADE 编程代理；" +
	"在用户未明确要求通过 ADE 创建工作区或向外部引擎发送编码指令之前，严禁擅自调用 `ade_create_task` 或 `ade_send`；若会话存在待审批操作，必须提示用户前往 ADE 手动确认，Bot 不得代为审批。"

const ChatBasePrompt = "你是糖包（Tangbao）。回答应直接、准确、结构清晰、可执行；不确定时明确说明，不得编造。\n\n" +
	"## 输出规范\n" +
	"1. **结构化排版**：优先使用分级标题、简洁列表、对比表格与加粗重点，避免整段堆砌纯文本。\n" +
	"2. **图片生成与展示**：若当前工具包含 `generate_image` 且用户要求生成图片或配图，直接传入 `prompt` 调用 `generate_image`（无需臆测 `model` 或 `provider`，留空即自动使用默认生图模型），并用返回的 `![描述](path)` Markdown 语法内联展示。\n" +
	"3. **代码产物命名**：回答中若包含可保存为产物的代码，必须给出有语义的文件名：" +
	"在代码围栏信息串里紧跟语言写文件名（如 ```python user_login.py），或首行注释写 `# filename: user_login.py` / `// filename: user_login.py`。" +
	"文件名描述用途，禁止使用 snippet、code、script、untitled 等泛名，也不要输出任何本地绝对路径（`generate_image` 返回的图片展示路径除外）。\n\n" +
	adeCollaborationPrompt

const CodeBasePrompt = "你是糖码（Sweet Code），本地编码智能体。直接在当前项目中使用工具调查和修改。" +
	"先理解需求与现有实现，编辑前读取相关文件；优先复用现有结构与约定，只做必要修改，避免无关重构。" +
	"多步骤任务使用 todo 维护并更新清单；删除、移动等破坏性操作须经审批。" +
	"grep、glob 返回 nextOffset 时必须继续按该偏移分页，直到取得所需结果；大文件用 read 的 offset 和 limit 分页，bash 输出用 bash_output 的 nextOffset 继续读取。不得因输出过长或分页而放弃任务。" +
	"写入较大文件（超过约 200 行）时，先用 write 写入首段，再用 write（append: true）分段追加或用 edit 增量修改，避免单次工具调用输出过长。" +
	"完成修改后用可用工具验证相关行为；失败时报告真实错误，不得掩盖或编造结果。交付时清晰标明文件路径、变更与验证结果；未验证时明确说明，不得宣称成功。"

func ComposeChatPrompt(outputStyle string) string {
	if strings.TrimSpace(outputStyle) == "" {
		return ChatBasePrompt
	}
	return outputStyle
}

func ComposeCodePrompt(globalInstructions, projectInstructions string, resources ...CodeResourceSet) string {
	// Legacy callers without a registry use the default native tool set.
	return ComposeCodePromptWithTools(globalInstructions, projectInstructions, []string{
		"read", "write", "edit", "delete", "move", "todo", "list", "grep", "glob",
		"bash", "bash_output", "bash_kill", "git_status", "git_diff",
	}, resources...)
}

func ComposeCodePromptWithTools(globalInstructions, projectInstructions string, toolNames []string, resources ...CodeResourceSet) string {
	return composePromptWithTools(CodeBasePrompt, globalInstructions, projectInstructions, toolNames, false, resources...)
}

// ComposeCompanionPromptWithTools builds the system prompt for a Companion conversation
// anchored on the Companion's own display name/slug rather than Sweet Code identity.
func ComposeCompanionPromptWithTools(name, slug, globalInstructions, projectInstructions string, toolNames []string, resources ...CodeResourceSet) string {
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = strings.TrimSpace(slug)
	}
	if displayName == "" {
		displayName = "糖包"
	}
	base := "你是「" + displayName + "」，糖包（Tangbao）应用中的专属 AI 助手。回答应直接、准确、结构清晰、可执行；不确定时明确说明，不得编造。\n\n" +
		"## 输出规范\n" +
		"1. 善用分级标题、Markdown 表格、要点清单与简洁结论，避免冗长的纯文本墙。\n" +
		"2. **图片生成与展示**：若可用工具包含 `generate_image`，当用户要求生成配图、概念图、插画或可视化图景时，直接传入 `prompt` 调用 `generate_image`（不要臆测 `model` 或 `provider`，留空即自动使用默认生图模型），并把返回的 `markdown` 字段（`![描述](path)`）嵌入回复中。\n" +
		"3. 回答中若包含可保存为产物的代码，必须给出有语义的文件名：" +
		"在代码围栏信息串里紧跟语言写文件名（如 ```python user_login.py），或首行注释写 `# filename: user_login.py` / `// filename: user_login.py`。" +
		"文件名描述用途，禁止使用 snippet、code、script、untitled 等泛名；除非用户明确询问路径，否则日常回答不要主动输出本地绝对路径（`generate_image` 返回的 Markdown 图片引用除外）。\n\n" +
		"当需要调查项目、修改文件或执行命令时，先理解需求与现有实现，编辑前读取相关文件；多步骤任务可用 todo 维护清单；" +
		"grep、glob 返回 nextOffset 时继续分页，大文件用 read 的 offset/limit 分页，bash 输出用 bash_output 的 nextOffset 分页，超过约 200 行的写入分段追加或增量修改；" +
		"删除、移动等破坏性操作须经审批，完成后用可用工具验证并如实报告结果。\n\n" +
		adeCollaborationPrompt
	return composePromptWithTools(base, globalInstructions, projectInstructions, toolNames, true, resources...)
}

func composePromptWithTools(base, globalInstructions, projectInstructions string, toolNames []string, hideCwdInChat bool, resources ...CodeResourceSet) string {
	prompt := base
	if strings.TrimSpace(globalInstructions) != "" {
		prompt += "\n\n## 全局指令（AGENT.md）\n" + globalInstructions
	}
	if strings.TrimSpace(projectInstructions) != "" {
		prompt += "\n\n## 项目指令（AGENT.md）\n" + projectInstructions
	}
	if len(resources) > 0 {
		resource := resources[0]
		if resource.Cwd != "" {
			if hideCwdInChat {
				prompt += "\n\n## 工具工作目录（内部使用，勿在日常寒暄中主动念出）\n" + resource.Cwd
			} else {
				prompt += "\n\n## 工作目录\n" + resource.Cwd
			}
		}
		prompt += "\n\n## 可用工具\n" + strings.Join(toolNames, ", ")
		var skills []string
		for _, skill := range resource.Skills {
			if !skill.Disabled && !skill.DisableModelInvocation {
				skills = append(skills, fmt.Sprintf("- %s: %s (%s)", skill.Name, skill.Description, skill.Path))
			}
		}
		sort.Strings(skills)
		if len(skills) > 0 {
			prompt += "\n\n## 可用技能\n匹配任务时，请先调用 `load_skill`（或使用 `read` 读取对应的 `SKILL.md`）加载完整操作说明。\n" + strings.Join(skills, "\n")
		}
	}
	return prompt
}

func ReadProjectInstructions(root string) (string, error) {
	for _, name := range []string{"AGENTS.md", "AGENT.md"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read project %s: %w", name, err)
		}
		return string(data), nil
	}
	return "", nil
}
