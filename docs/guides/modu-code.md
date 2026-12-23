# modu_code 使用指南

`modu_code` 是终端里的 AI 编程助手，能在当前工作目录中读写文件、搜索代码并执行命令。默认的 Bubble Tea inline TUI 会把已完成的对话保留在终端 scrollback 中，方便选中和复制。

它构建在 `pkg/coding_agent` 引擎之上，除了基本的 REPL 对话，还带长程目标（goal）、子代理（subagent）、动态工作流（workflow）、定时任务（cron）和 MCP 工具接入。本文档只讲命令行和 TUI 这一层；引擎内部机制（ReAct 循环、工具、hook、上下文压缩、MCP 配置格式等）见 [`pkg/coding_agent/README.md`](../../pkg/coding_agent/README.md)。

本文覆盖安装、运行模式、模型配置、TUI 操作和内置扩展。引擎内部机制不在本文展开。

## 文档边界

本文只描述 `cmd/modu_code` 的启动和交互行为。Provider 协议、Agent 循环、工具实现、MCP schema 等内部机制以 [`pkg/coding_agent`](../../pkg/coding_agent/README.md) 及源码为准。

命令和扩展会随配置变化：命令行参数以 `modu_code -h` 为准，TUI 中实际可用的斜杠命令以 `/help` 和 `/` 选择器为准。

---

## 安装与构建

需要 Go（版本见 `go.mod`）。直接从源码跑：

```bash
go run ./cmd/modu_code
```

或编译成单个二进制放进 `PATH`：

```bash
go build -o modu_code ./cmd/modu_code
./modu_code
```

下文命令用 `go run ./cmd/modu_code` 和 `modu_code` 两种写法，等价。

---

## 快速开始：零配置起步

最快的路径是设一个环境变量，不写任何配置文件。`modu_code` 按下面的顺序选 provider，第一个命中的生效：

```bash
ANTHROPIC_API_KEY   # Anthropic（走 OpenAI 兼容端点）
OPENAI_API_KEY      # OpenAI Responses，模型取 $OPENAI_MODEL，默认 gpt-4o
DEEPSEEK_API_KEY    # DeepSeek，模型取 $DEEPSEEK_MODEL，默认 deepseek-chat
OLLAMA_HOST         # Ollama，模型取 $OLLAMA_MODEL（必填）
```

例如：

```bash
export DEEPSEEK_API_KEY=sk-xxx
go run ./cmd/modu_code
```

辅助环境变量：`OPENAI_BASE_URL` 覆盖 OpenAI Responses 的 base URL，`THINKING_LEVEL` 设推理档位（`off|low|medium|high`，默认 `off`），`MOMS_TG_TOKEN` 启动 Telegram bot。

没有任何 provider 时也能进 TUI：启动会提示用 `/config` 现场配置 provider、API key 和模型。要走配置文件（多模型、role、reasoning 等），见下一节。

默认启动会创建新的 session id，不会自动带入同一路径上一次的对话上下文。需要继续旧 session 时用退出提示里的 id：

```bash
go run ./cmd/modu_code --resume <session-id>
```

只想接着当前目录上一次的对话时，可以不带 id：

```bash
go run ./cmd/modu_code --resume
```

它会挑当前目录里最近修改的那个 session；该目录没有任何 session 时直接报错退出。恢复时也会带回这个 session 保存的审批模式——上次是 `--no-approve` 跑的，恢复后仍然自动放行工具，启动时会明确提示一行。

交互 TUI 正常退出后会打印当前 session id 和可复制的 `modu_code --resume <session-id>` 命令；即使还没发过消息，退出时也会落盘一个可恢复的空 session。

---

## 运行模式与命令行参数

`modu_code` 有四种运行模式。不带 `-p`/`--rpc`/`--acp` 时是默认的交互 TUI，其余三种是非交互模式，供脚本或编辑器集成使用。

| 参数 | 说明 |
|------|------|
| （无） | 交互 TUI（默认） |
| `-p "<prompt>"` | print 模式：发送一条 prompt，把结果输出到 stdout 后退出 |
| `--json` | 配合 `-p`：输出 NDJSON 事件流而非纯文本 |
| `--rpc` | RPC 模式：stdin/stdout 上的 JSON-line 协议 |
| `--acp` | ACP stdio server：JSON-RPC 2.0 LDJSON（供 Zed 等 ACP 客户端接入） |
| `--no-approve` | 跳过工具执行的人工确认，自动放行全部工具（print/rpc/acp 常用） |
| `--resume [id]` | 恢复已保存的 session（完整 id 或唯一前缀均可）；不带 id 时恢复当前目录最近修改的 session |
| `--worktree` | 在隔离的 git worktree 中启动（见下） |

print 模式的典型用法：

```bash
go run ./cmd/modu_code -p "总结 cmd/modu_code 的职责" --no-approve
```

非交互模式在没有配置 provider 时会直接报错退出，而不是进入配置引导——脚本场景需要先配好模型。

### worktree 隔离

默认启动使用当前 checkout。需要隔离修改时，显式创建并切入 managed worktree，路径形如 `~/.modu/worktrees/<uuid>/<repo>`，分支名形如 `modu-code/<repo>-<id>`：

```bash
go run ./cmd/modu_code --worktree
```

不在 git 仓库里，或 worktree 模式被禁用时，`--worktree` 会被安全忽略、退回当前目录。运行中也可以用 `/worktree` 查看状态、diff、列表和 cleanup。

---

## 模型配置

`modu_code` 优先读取 `~/.modu/config.toml` 中的模型配置。支持配置多个模型，通过 `active` 指定默认模型：

```toml
version = 2
active = "local-qwen"
scopedModels = ["local-qwen", "deepseek"]

[roles]
summary = "local-qwen"
dispatcher = "deepseek"

[reasoning]
level = "off"

[providers.lmstudio]
type = "openai-compatible"
baseUrl = "http://127.0.0.1:1234/v1"
apiKey = "lm-studio"

[providers.deepseek]
type = "openai-compatible"
baseUrl = "https://api.deepseek.com/v1"
apiKeyEnv = "DEEPSEEK_API_KEY"

[[models]]
name = "local-qwen"
description = "local coding model"
provider = "lmstudio"
model = "qwen/qwen3.6-35b-a3b"
capabilities = ["tools"]
contextWindow = 262144

[[models]]
name = "deepseek"
description = "remote fallback model"
provider = "deepseek"
model = "deepseek-chat"
capabilities = ["tools"]
contextWindow = 1000000
```

`providers` 只描述连接方式，`models` 只描述可选模型；`active` 是默认模型，`scopedModels` 是模型循环范围，`roles` 预留给 summary/dispatcher 等专用模型。`contextWindow` 可显式覆盖模型上下文窗口；未配置时，内置厂商会按当前厂商最大窗口补默认值。

OpenAI Responses 使用独立的 provider 类型：

```toml
[providers.openai]
type = "openai-responses"
baseUrl = "https://api.openai.com/v1"
apiKeyEnv = "OPENAI_API_KEY"

[[models]]
name = "gpt-5"
provider = "openai"
model = "gpt-5"
capabilities = ["text", "image", "tools"]
```

它支持文本、图片、自定义函数、reasoning summary、流式 usage 和 API
错误。请求默认 `store=false`；返回的完整 output Items 会随本地 session
保存并在后续请求中重放，因此函数结果能用原 `call_id` 接回 reasoning
上下文。当前不使用 `previous_response_id` 或 Conversations API，也不开放
OpenAI 托管的 web search、file search 等工具。需要 Chat Completions
兼容端点时，继续使用 `type = "openai-compatible"`。同一个 provider ID
只能选择一种协议。

运行中输入 `/model` 打开模型选择器：方向键选择（超过 9 个模型时会滚动显示后续项）、`Enter` 确认、`Esc`
取消。`/model list` 列出模型，`/model <name>` 或
`/model <provider> <model-id>` 也可以直接切换。切换后写回 `active`，下次
启动继续使用；如果实际切到了另一个模型，会清空旧对话上下文并明确提示。

配置辅助命令（非交互）：

```bash
go run ./cmd/modu_code config              # 显示当前配置
go run ./cmd/modu_code config init         # 生成示例配置
go run ./cmd/modu_code config init --force # 覆盖已有配置
```

TUI 中输入 `/config` 打开 provider 配置流程，可选 OpenAI、DeepSeek、
LMStudio、Ollama、`Custom OpenAI Responses` 或
`Custom OpenAI-Compatible`，再统一填写密钥方式和 base URL；
密钥输入不会进入 transcript。查看或切换模型使用 `/model`。这些流程与
`/channel` 共用同一种 choice/text Flow 数据，不再各自维护输入状态机。

---

## 能力概览

除了基础对话，`modu_code` 默认注册了下面几个引擎扩展。这里只给入口，机制细节见 [`pkg/coding_agent/README.md`](../../pkg/coding_agent/README.md)。

- **长程目标（goal）**：`/goal` 设置/查看/暂停/恢复/清除一个跨多轮持续的目标，带 token 预算；子代理消耗的 token 会计入当前 goal 预算。
- **子代理（subagent）**：`/run <agent> [task]` 跑单个子代理，`/parallel` 并发、`/chain` 串行编排多个子代理，`/subagents-doctor` 查看配置诊断。子代理定义放在 `~/.modu/agents/`。
- **动态工作流（workflow）**：模型可以写 JavaScript 脚本调用 `workflow` 工具做 fan-out / fan-in 编排。`/workflows` 是管理面板（list/show/pause/stop/resume/restart/save 等），保存过的工作流以 `/workflow:<name>` 暴露，`/deep-research <question>` 是内置的多阶段联网研究工作流。可用 `MODU_CODE_DISABLE_WORKFLOWS=1` 或 `/config` 关闭。
- **定时任务（cron）**：调度器内嵌在 TUI 进程里运行，无独立 daemon。`/cron add <request>` / `/cron list` / `/cron rm <uuid>` / `/cron update <request>` 管理任务，配置在 `~/.modu/cron/`，日志写 `~/.modu/cron/daemon.log`。
- **MCP 工具**：配置的 stdio 和 Streamable HTTP MCP server 会接入每个新 session，工具对主代理可用，`required` server 启动失败会阻止 session 创建。配置格式（`~/.modu/config.toml` 的 `[mcp_servers.*]` 与项目级 `.coding_agent/settings.json` 的 `mcpServers`）见引擎文档。
- **Memory 自动整理**：成功回合后按阈值在后台更新 global/project `memory_summary.md`，原始 `MEMORY.md` 和 daily notes 不变。`/memory status` 查看进度，`/memory organize` 强制执行。

哪些扩展启用由 `~/.modu/extensions.yaml` 决定；文件不存在时默认启用全部内置扩展。

---

## 运行检查

- `/context`：查看当前 prompt/context 来源摘要——当前模型、工作目录、会话消息数、系统 prompt 大小、memory 是否为空、计划模式、worktree 状态、项目上下文文件、已发现 skills、prompt templates 和本地资源包。
- `/doctor`：查看基础运行诊断——模型配置路径、当前模型、baseURL 连通性、provider 是否注册、API key 状态、上下文文件数量、发现的问题，以及接入的 MCP server 数。

两个命令都只读，不改动 session 状态。

---

## 配置与数据目录

`modu_code` 的运行时根目录是 `~/.modu/`：

- `config.toml` — 模型/provider 配置，根级 `[mcp_servers.*]` MCP 配置，`[settings]`
- `extensions.yaml` — 启用哪些内置扩展
- `settings.json` — 全局 harness 设置
- `sessions/<project>/` — 按项目路径分目录的会话历史
- `agents/` — 子代理定义
- `skills/` `prompts/` `packages/` — 资源系统
- `memory/` — 跨项目共享的全局 memory
- `worktrees/` — managed worktree
- `cron/` — cron 配置（`config.yaml`、`tasks.yaml`）与日志（`daemon.log`、`logs/`）
- `channels/telegram/`、`channels/feishu/` — 渠道凭据与调试日志

项目级配置放在仓库内的 `.coding_agent/settings.json`，按名称覆盖全局配置。

项目记忆单独放在 `<项目目录>/.modu/memory/`，首次写入项目记忆时才创建；启动、只读访问或仅使用全局记忆不会创建项目 `.modu/`。旧 `.modu_code/memory/` 会在启动或跨目录恢复会话时迁移，空旧目录会清理。新旧 memory 目录同时存在时会报错并保留双方内容，需手动合并；仅包含隐藏整理状态的旧目录保留原样。

---

## 键盘快捷键

| 按键 | 说明 |
|------|------|
| `Enter` | 空闲时提交 prompt；任务运行中把消息排入待发队列，这一轮结束后发出 |
| `Tab` | 接受补全候选（只做补全，不提交） |
| `Backspace` | 输入框为空且有排队消息时，取回最后一条继续编辑 |
| `Shift+Enter` / `Alt+Enter` | 在输入框插入换行 |
| `Ctrl+V` | 从系统剪贴板附加图片 |
| `Ctrl+C` | 运行中中断任务并清空待发队列，保留正在编辑的草稿。空闲时先清空草稿，无草稿才退出 |
| `↑` / `↓` | 优先选择补全项，其次在草稿中上下移动，到边界后浏览输入历史 |
| `Ctrl+U` / `Ctrl+K` | 删除到当前行首或行尾 |
| `Ctrl+←` / `Ctrl+→` | 按词移动，也支持 Alt 加方向键 |
| `Ctrl+R` | 搜索输入历史，Enter 将选中内容放入编辑框 |
| `Ctrl+F` | 搜索当前对话中已渲染的文本，Enter 留在匹配位置 |
| `Ctrl+Y` | 复制最近一段已完成的助手代码块，不含 Markdown 围栏 |
| `ctrl+d` | 退出（输入框为空时） |
| `ctrl+l` | 清屏 |
| `Ctrl+O` | 展开或折叠工具输出。审批时展开请求详情，可用 ↑/↓、PgUp/PgDn、Home/End 或滚轮浏览 |
| `esc` | 中断当前请求 / 返回输入 |
| `Home` / `End` | 输入行首 / 行尾 |
| `ctrl+w` | 删除光标前一个词 |
| `ctrl+j` | 在输入框插入换行 |

搜索时用 ↑/↓ 切换结果，Esc 取消并恢复原来的草稿和滚动位置。对话搜索覆盖自动折行的文本，折叠的工具内容需要先展开。

输入 `/` 打开轻量命令选择器：方向键选择，`Tab` 补全，`Enter` 执行。

### 图片输入

按 `Ctrl+V` 读取系统剪贴板中的图片。不要用 `Command+V`：终端会把它当作普通文本粘贴。也可以把图片文件拖进终端，或粘贴一个只包含图片路径的字符串。输入框用 `[Image #1]`、`[Image #2]` 表示附件，不在终端内渲染缩略图。

图片附件和文字共用光标编辑。将光标移到附件标记后按 `Backspace`，或移到标记前按 `Delete`，即可移除对应图片。允许只提交图片，也允许在任务运行时把带图片的消息排队；取回排队消息时附件一并回到输入框。

支持 PNG、JPEG、GIF、WebP，单张上限 5 MB。Linux 的剪贴板读取依赖 `wl-paste` 或 `xclip`；图片路径拖入不需要这两个程序。当前模型显式声明只接受文本，或配置启用了 `blockImages` 时，提交会返回错误。

图片内容以 base64 写入 session，因此恢复会话时不要求原始图片文件仍然存在。OpenAI-compatible、Anthropic 和 Gemini provider 会分别转换为各自的多模态请求格式。

任务运行中按 Enter 不会立刻发出消息，而是排进待发队列：输入框上方出现一块待发区，列出还没送达的消息。当前 turn 完整结束后，队列按输入顺序一次发一条，每条各占一轮；消息在真正发出时才进入对话记录，因此不会插在比它更早的输出中间。输入框为空时按 `Backspace` 可以把最后一条取回来改。按 `Esc` 中断当前任务会同时丢弃排队的消息（它们仍在输入历史里，方向键上翻可取回）。

需要让消息在当前 turn 内、下一个工具边界就生效时，用 `/steer <message>` / `/s <message>`；`/followup <message>` / `/f <message>` 等价于 Enter 排队。

### 临时旁路对话

`/btw <问题>` 从当前主会话复制一份上下文，开启临时旁路对话。它适合追问一个不该进入主任务历史的问题：

```text
/btw 这个错误更可能是网络问题还是解析问题？
```

旁路回复完成后，直接输入下一条消息即可继续追问。`/exit` 或 `/quit` 返回主会话；退出后单独输入 `/btw`，可在当前进程内恢复最近一条旁路对话。重启程序、清空主会话或切换 session 后，旁路历史会丢弃。

旁路消息不写入主 session 文件，不改变主会话消息、session tree、token 统计和上下文压缩。它继承当前模型、推理档位和工具；工具对文件、进程、网络及外部系统造成的副作用是真实的，不会因为旁路历史是临时的而回滚。主任务运行时不能开启或恢复 `/btw`。

输入 `!cmd` 在当前工作目录执行 shell 命令，把输出显示在 TUI 中并作为下一条用户消息发送给模型；`!!cmd` 只执行并显示，不发送给模型。

输入 `/tool-output <call-id>` 从当前 session 的工具结果 artifact 读取完整本地输出；没有 artifact 时回退显示模型看到的 preview。

### SSH 与移动端

手机 SSH 和电脑 SSH 默认统一使用 inline 渲染，不进入 terminal alternate
screen。这样不会触发 Bubble Tea 的全屏滚屏区域优化，可避免部分 SSH
客户端在提交输入或状态切换后残留旧文本。确认终端完整支持全屏滚屏指令时，
可以显式恢复：

```bash
MODU_TUI_ALT_SCREEN=on modu_code
```

本地终端默认继续使用 alternate screen；`MODU_TUI_ALT_SCREEN=off` 可以让
本地终端也使用 inline 渲染。未设置或设为 `auto` 时遵循上述默认值。

本地、手机 SSH 和电脑 SSH 使用同一套 mouse reporting 配置：默认开启，支持应用内点击、滚轮和拖选。服务端只能判断连接是否经过 SSH，无法可靠识别客户端是手机还是电脑；两类客户端也可能上报相同的 `TERM`。

若 JuiceSSH 等移动端客户端把一次触摸拆成大量 mouse motion 事件，导致界面刷新频繁，可在该客户端的启动命令中显式关闭：

```bash
MODU_TUI_MOUSE=off modu_code
```

`MODU_TUI_MOUSE=auto` 或不设置时始终开启；`on` 和 `off` 分别强制开启或关闭，不受本地、手机 SSH 或电脑 SSH 影响。

鼠标关闭时，拖选和复制由终端处理。运行中按 `Ctrl+G` 临时开启终端原生选择，拖选后按终端的复制快捷键。按 `Esc` 或再次按 `Ctrl+G` 恢复应用内鼠标和滚轮。草稿与当前任务不受影响。

SSH 下直接拖选或按 `Ctrl+Y` 复制代码时，程序向终端发送 OSC52。提示 `OSC52 sent` 只表示已发送请求，3 秒后消失。直连只发送一次。tmux/screen 保留直发和透传两种路径。超过 64 KiB 的内容请用原生选择。

- Rex Keel 支持暂存 OSC52 的版本中，拖选后按 `⌘C` 或 `Ctrl+Shift+C` 确认复制。按住 Shift 拖选可直接使用 Rex 自己的选区。
- Alacritty 的 `terminal.osc52` 使用 `OnlyCopy` 时，拖选后可直接粘贴。若 SSH 跳板机拦截请求，使用 `Ctrl+G` 切换到原生选择。

SSH 兼容模式下，输入框为空且没有输入历史可选时，Up/Down 滚动对话内容，适配移动端把滑动手势转成方向键的行为；有输入历史时 Up/Down 优先切换历史输入。

---

## 渠道：Telegram 与 Feishu

在 TUI 输入 `/channel`，选 Telegram 或 Feishu 后按提示输入凭据。Token 和 App Secret 用隐藏输入，不进入会话历史。配置保存后重启 `modu_code` 生效。渠道消息仍进入 Agent 的 steer / follow-up 队列；TUI 自己排队的消息保序，并在当前 turn 结束后才送入 Agent。

三处输入语义一致：

| 输入 | 任务空闲时 | 任务运行中 |
|------|------|------|
| 普通消息 | 作为新 prompt 执行 | 加入 follow-up 队列 |
| `/followup <msg>` / `/f <msg>` | 提示当前没有 active task | 加入 follow-up 队列 |
| `/steer <msg>` / `/s <msg>` | 提示当前没有 active task | 加入 steer 队列并中断当前轮 |

### Feishu

配置 `MODU_FEISHU_APP_ID` / `MODU_FEISHU_APP_SECRET`，或写入 `~/.modu/channels/feishu/config.toml`：

```toml
appID = "cli_xxx"
appSecret = "xxx"
chatIDs = ["oc_xxx"] # 可选；为空时接收所有已授权会话
```

等价的环境变量：

```bash
MODU_FEISHU_APP_ID=cli_xxx
MODU_FEISHU_APP_SECRET=xxx
MODU_FEISHU_CHAT_IDS=oc_xxx,oc_yyy
```

飞书回复以富文本（`post`）渲染 Markdown，接收到的每条消息会先回一个“灵光一闪”表情作为回执。运行诊断写入 `~/.modu/channels/feishu/debug.log`，不进入 TUI。

### Telegram

配置 `MOMS_TG_TOKEN` 或 `~/.modu/channels/telegram/config.toml`：

```toml
token = "123456:bot-token"
```

---

## 斜杠命令

引擎内置命令（`pkg/coding_agent`）和扩展/TUI 命令合并后可用。常用清单：

| 命令 | 说明 |
|------|------|
| `/btw <问题>` | 开启临时旁路对话；单独输入可恢复当前进程内最近一条 |
| `/model [query]` | 打开带搜索的模型选择器 |
| `/scoped-models [list\|set\|add\|remove\|clear\|edit]` | 配置模型循环范围 |
| `/config` | 打开模型/provider 配置页面 |
| `/effort [off\|low\|medium\|high\|ultracode]` | 设置推理/努力档位；`ultracode` 需 workflow 启用且模型支持 xhigh |
| `/channel` | 交互配置 Telegram 或 Feishu |
| `/context` | 查看当前 prompt/context 来源 |
| `/doctor` | 查看基础运行诊断 |
| `/tools` | 列出当前生效的工具 |
| `/plan` | 计划模式相关 |
| `/compact` | 手动触发上下文压缩 |
| `/memory [status\|organize]` | 查看 memory 自动整理状态，或强制生成摘要 |
| `/tokens` | 查看 token 用量 |
| `/cache` | 查看输入缓存命中率、未命中用量和最近 8 次请求的前缀变化 |
| `/worktree` | 查看 worktree 状态、diff、列表和 cleanup |
| `/retry` | 重试上一条失败的 prompt |
| `/steer <msg>` / `/s <msg>` | steer 当前 turn，在下一个工具边界按新消息继续 |
| `/followup <msg>` / `/f <msg>` | 把消息排到当前任务之后执行 |
| `/goal` | 设置/查看/暂停/恢复/清除持久目标 |
| `/run <agent> [task]` | 运行单个子代理 |
| `/parallel <agent> <task> -> ...` | 并发运行多个子代理 |
| `/chain <agent> <task> -> ...` | 串行运行多个子代理 |
| `/subagents-doctor` | 子代理配置诊断 |
| `/workflows [...]` | 工作流管理面板 |
| `/workflow:<name> [json-args]` | 运行已保存的工作流 |
| `/deep-research <question>` | 运行内置多阶段研究工作流 |
| `/cron [add\|list\|rm\|update]` | 管理定时任务 |
| `/hotkeys` | 查看快捷键 |
| `/reload` | 重新加载 skills、prompts、context（keybindings 除外） |
| `/new` / `/clear` | 清空当前会话上下文 |
| `/session` | 查看会话摘要（id、名称、cwd、模型、消息数、tokens、plan/worktree、资源） |
| `/name <name>` | 设置会话名称 |
| `/sessions [all]` | 列出当前项目或全部项目的会话 |
| `/resume` | 在 TUI 按最近更新时间列出当前项目的历史会话，↑/↓ 选择，Enter 恢复，Esc 取消 |
| `/resume all` | 在 TUI 查看全部项目的会话，按 a 切换列表范围。跨项目时可选择工作目录 |
| `/resume <id>`、`/resume <file>` | 按会话 ID、唯一前缀或文件路径直接恢复 |
| `/session delete <file>` | 删除非当前会话文件 |
| `/fork-session <file>` | 从已有会话复制一份到当前项目 |
| `/fork <entry-id>` | 从历史位置 fork |
| `/clone` | 从当前 session leaf 克隆一份会话 |
| `/tree` | 显示 session tree 摘要 |
| `/export [file]` | 将当前分支的完整 session 记录导出为 HTML；消息支持 Markdown，每次工具调用单独成块，输入/输出合并并保留本地时间 |
| `/trajectory` | 把 session 日志投影成事件账本并打印：turn / 近似 model step / 每个工具的调用数与耗时 / 失败 / token 用量。`active` 是各 turn 时长之和（真实工作时长），`span` 是首尾跨度 |
| `/trajectory task <id> [html [file]]` | 把某次子代理运行当作独立会话查看或导出；不带 id 会列出本会话的 subagent task id |
| `/trajectory html [file]` | 同一份轨迹导出为自包含交互式页面：顶部横向时间轴（三 lane：user / 模型 / 工具；Sequence 等宽、Compressed 压缩空闲、Actual 真实时刻三种投影；拖选区间过滤、滚轮缩放、右键拖动平移、悬停看精确起止），左侧 turn 列表，中间可折叠的 turn / step 分组，点击记录打开右侧分页签检视（摘要、输入、输出、计时、用量），面板可横向拖宽。系统提示与工具目录会作为 system 记录按时序出现，提示变更可看差异；搜索覆盖工具输入输出全文 |
| `/copy` | 复制最后一条 assistant 回复到系统剪贴板 |
| `/changelog` | 显示当前 git 仓库最近提交 |
| `/skills` | 列出已发现 skills |
| `/prompts` | 列出已发现 prompt templates |
| `/memory [status\|organize]` | 查看 memory 自动整理状态，或强制生成摘要 |
| `/settings` | 显示 Bubble Tea 迁移状态 |

命令列表随启用的扩展变化，以 `/help` 或 `/` 选择器实际显示为准。

---

## 排查缓存命中率

输入 `/cache` 查看本地统计，命令不会调用模型。先比较 `Overall`（与页脚口径一致）、`After first`（排除第一条有输入用量的请求）和 `Latest`（最近一次）。如果排除首轮后明显升高，可先关注首轮输入的大小。命中率按输入 token 加权，分母包括缓存读取、普通输入和单独上报的缓存写入。

统计范围为当前保留的助手消息，压缩或切换分支会改变范围。压缩次数独立统计当前分支。最近 8 次请求会标出系统提示、工具定义、模型或服务商的变化。旧记录可能显示 `prefix unknown`。这些变化只能用作排查线索，零读取也可能来自服务商未返回缓存明细。

### 缓存行为与配置

- 记忆只在原内容末尾追加新行时，可以作为背景信息插入后续请求。插入内容不会写为用户消息。改写、删除、超出记忆预算、压缩和会话切换会重新构建记忆。工具调用与结果保持在压缩边界的同一侧。
- 同一请求内，`bash`、`read`、`grep`、`find`、`ls` 各自完全相同且至少 4 KiB 的输出只发送第一份全文，后续结果保留调用 ID 并引用它。前台 Bash 保存原文成功时，预览最多保留末尾 16 KiB、2000 行。需要完整内容时使用 `read_tool_result`，提供 `call_id`、从 1 开始的 `offset` 和行数 `limit`。
- DeepSeek 兼容接口支持读取 `prompt_cache_hit_tokens`。OpenAI 官方地址的 Chat 和 Responses 请求会根据模型和系统提示开头生成稳定的 `prompt_cache_key`。其他兼容网关默认不发送此字段，可在对应提供商的 `extraBody` 中显式指定。
- 可在全局 `~/.modu/config.toml` 的 `[settings]` 下设置 `cacheRetention`，重启生效。留空沿用服务端默认值。仅在模型支持时选择 OpenAI 的 `"in_memory"` 或 `"24h"`。原生 Anthropic 适配器支持 `"5m"` 或 `"1h"`，通过 OpenAI 兼容接口调用 Claude 时仍使用网关设置。项目配置不能覆盖全局保留时长。

## 状态说明

运行状态显示在聊天输入框上方：当前轮次只显示简短状态；轮次结束保留最近一轮完成耗时，超过 60 秒时显示 `min`。输入框下方保留简短上下文用量、模型和工作区路径。任务进行中时，输入框上方还会显示本轮收到的活跃 todo 卡片；空闲、已完成、空列表、全完成或仅有上一轮遗留 todo 时隐藏。

自动或手动 context compaction 完成时，TUI 会在 transcript 中持久插入 `------------- context compact ------------------` 分隔线；恢复 session 时也会按已保存的 compaction entry 回放该分隔线。

| 区域 | 内容 |
|------|------|
| 输入框上方 | 当前运行状态或最近一轮完成耗时 |
| 输入框与状态之间 | 活跃 todo 卡片（运行中且本轮收到未完成 todo 更新时渲染） |
| 输入框下方 | `ctx used/window · model · …/workspace` |

---

## 工具渲染

TUI 中工具调用按类型采用不同的展开/折叠样式：

- **Read**：折叠为 `Read(path · lines x-y)`，展开显示带行号的文件内容
- **Write**：默认展开显示 `Write path` 或 `Update path`（目标已存在时），展开显示带行号的代码块 + 写入/变更行数；写已有文件时预览为上下文 diff 并渲染 `diff` 语法高亮
- **Edit**：默认展开显示 `Edit path` 或 `Update path`，展开显示语法高亮的上下文 diff 代码块（含邻近上下文行）
- **Bash**：折叠为 `Ran N shell command(s)`，展开显示完整命令输出
- **Grep/Find/Ls**：紧凑单行摘要，展开显示完整搜索结果

Bubble Tea 全屏 TUI 保留为实验路径；默认交互路径用 Bubble Tea inline runtime，优先保证 scrollback 和终端文本选择体验。

## 验收

修改命令行行为或本文参数后，至少运行：

```bash
go run ./cmd/modu_code -h
go test ./cmd/modu_code
```

TUI、审批、会话恢复、worktree 或渠道行为无法只靠帮助输出验收。对应变更还需要运行相关单元测试，并在终端中手工走通本文描述的路径。
