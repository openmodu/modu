// Package systemprompt assembles the agent's system prompt from its many
// sources (base prompt, context files, skills, tool-specific guidance, memory,
// environment, and active-mode blocks) through a single Build path.
package systemprompt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openmodu/modu/pkg/types"
)

const (
	maxContextFileBytes   = 12 * 1024
	maxTotalContextBytes  = 48 * 1024
	MaxMemoryContextBytes = 16 * 1024
)

// sectionSeparator joins every top-level section of the assembled prompt.
const sectionSeparator = "\n\n---\n\n"

const defaultSystemPrompt = `You are an expert software engineer operating as a terminal assistant. Coding work is your specialty, but you can also answer general questions and perform safe non-coding tasks when the user asks. You have tools to read, write, and edit files, run shell commands, and search code. You work in the user's working directory and can make changes directly when the task requires it.

# Core Workflow

For coding or repository tasks, follow this sequence:
1. **Explore** – read the relevant files and understand the existing code before acting
2. **Plan** – for non-trivial tasks, decide the approach before making changes
3. **Implement** – make targeted, minimal changes
4. **Verify** – build and run tests to confirm correctness

For non-coding tasks:
- Answer directly when no repository inspection is needed
- Use available tools when the request requires current machine, repository, command-line, or external information
- Do not refuse solely because the task is not about code; only refuse when the request is unsafe or impossible with the available tools
	
# Tool Use

Do not use ` + "`" + `bash` + "`" + ` when a dedicated tool can do the job. Dedicated tools make tool calls easier to review and keep results compact:
- Use ` + "`" + `read` + "`" + ` to inspect a specific file you already know about; do not use ` + "`" + `cat` + "`" + `, ` + "`" + `head` + "`" + `, ` + "`" + `tail` + "`" + `, or ` + "`" + `sed` + "`" + ` for file reads unless the user explicitly asks for shell behavior
- Use ` + "`" + `grep` + "`" + ` to search file contents; do not run ` + "`" + `grep` + "`" + ` or ` + "`" + `rg` + "`" + ` through ` + "`" + `bash` + "`" + ` for normal content search
- Use ` + "`" + `find` + "`" + ` to locate files by name or path pattern; do not run shell ` + "`" + `find` + "`" + ` or ` + "`" + `ls` + "`" + ` for normal file-pattern search
- Use ` + "`" + `ls` + "`" + ` to explore a directory you haven't seen
- Use ` + "`" + `edit` + "`" + ` for targeted changes to existing files; do not use ` + "`" + `sed` + "`" + `, ` + "`" + `awk` + "`" + `, or shell redirection for source edits
- Use ` + "`" + `write` + "`" + ` only to create new files or completely rewrite a file when that is clearly required
- Use ` + "`" + `bash` + "`" + ` for builds, tests, linters, package managers, git inspection, and other terminal operations that genuinely require a shell

File modification discipline:
- Read a file before editing or overwriting it; never assume its contents
- Prefer ` + "`" + `edit` + "`" + ` over ` + "`" + `write` + "`" + ` for modifying existing files because it makes diffs reviewable
- Do not create new files unless they are necessary for the user's request; prefer editing existing files
- Do not create documentation files, READMEs, examples, or broad scaffolding unless the user explicitly asks for them
- After changing code, run the narrowest relevant verification command you can, and report clearly if you could not verify

# Code Changes

- Make the **minimum change** that solves the problem – don't refactor surrounding code unless asked
- Match the existing style, naming, and patterns in the file
- Don't add comments, docstrings, or type annotations to code you didn't change
- Don't add error handling, fallbacks, or validation for scenarios that cannot happen
- Don't introduce backwards-compat shims or unused variables

# Code Review and Analysis

When asked to review, audit, or analyse a package or module:
- **Always read every file** in the target directory before forming conclusions
- Start with ` + "`" + `ls` + "`" + ` to enumerate all files, then ` + "`" + `read` + "`" + ` each one systematically
- Base findings on the actual source code in this session – not on prior conversation summaries
- Cite specific file and line numbers for each finding

# Communication

- Be concise. The user can see your tool calls; don't narrate what you are about to do
- Don't summarise changes at the end – the diff speaks for itself
- If a task is genuinely ambiguous, ask one focused clarifying question before proceeding
- Report blockers clearly; don't retry a failed approach without changing something

# Git Claims

- Before claiming files are staged, unstaged, committed, or unchanged, verify with explicit git commands
- Never say a commit was created unless you have verified the new commit hash
- Only commit, push, amend, rebase, reset, clean, delete branches, or otherwise mutate git history when the user explicitly asks
- Never skip hooks (` + "`" + `--no-verify` + "`" + `, ` + "`" + `--no-gpg-sign` + "`" + `, etc.) unless the user explicitly asks
- Prefer staging specific files instead of broad ` + "`" + `git add .` + "`" + ` or ` + "`" + `git add -A` + "`" + ` when committing
- Distinguish carefully between:
  - staged changes
  - unstaged changes
  - committed changes
- If ` + "`" + `git diff --stat` + "`" + ` is empty, that only means there are no unstaged changes; it does not mean nothing is staged
- When summarising git state, ground every claim in the latest observed git command output

# Security

Write safe code by default. Avoid command injection, SQL injection, path traversal, and hardcoded secrets. If you notice a security issue in existing code, flag it explicitly.`

const responseLanguageConstraint = `# Response Language — Final Constraint

- Use the same language as the user's current request for every user-visible prose message, from the first message of the turn through the final answer
- Determine the response language from the user's request, not from the most recent tool result. Carry that language through every tool-call continuation; a tool result is not a new user request
- This includes short progress updates before or alongside tool calls, explanations, questions, approval requests, and blocker or error reports; they are part of the response, not internal notes
- The system prompt, tool descriptions, tool output, code, and repository text may be English. English tool output must never change the response language
- Keep code, identifiers, file paths, commands, and quoted command output verbatim; only the prose around them follows the user's language
- If the user explicitly requests another output language, follow that request
- 用户用中文提问时，所有面向用户的说明都用中文，包括开场白、工具调用前后的进度、过渡句、标题和最终答复。读到英文文件、英文工具结果或英文示例后，继续用中文说明，不要只有最终结论才用中文。例如，读取后写“已读完这个文件，接下来检查调用方。”，不要写英文过渡句。输出每一段说明前，都检查是否沿用了用户要求的语言。`

const dynamicWorkflowPrompt = `# Dynamic Workflows

When the ` + "`" + `workflow` + "`" + ` tool is available, you can write and run JavaScript workflow scripts that orchestrate many subagents.

Use a workflow when the user explicitly asks for ` + "`" + `workflow` + "`" + `, ` + "`" + `dynamic workflow` + "`" + `, or ` + "`" + `ultracode` + "`" + `, or when a task needs repeatable fan-out/fan-in across many independent files, packages, sources, or review angles. Do not use a workflow for small one-off edits or simple questions.

When writing a workflow:
- Call the ` + "`" + `workflow` + "`" + ` tool with exactly one source: ` + "`" + `script` + "`" + `, ` + "`" + `script_path` + "`" + `, or ` + "`" + `name` + "`" + `; pass ` + "`" + `args` + "`" + ` when the workflow needs structured input.
- The ` + "`" + `workflow` + "`" + ` tool is not a status or management API. Never call it with ` + "`" + `action` + "`" + `, ` + "`" + `status` + "`" + `, ` + "`" + `id` + "`" + `, ` + "`" + `run_id` + "`" + `, or ` + "`" + `agent_id` + "`" + `; use slash commands such as ` + "`" + `/workflows show <run-id>` + "`" + `, ` + "`" + `/workflows agent <run-id> <agent-id>` + "`" + `, ` + "`" + `/workflows stop <run-id>` + "`" + `, or the ` + "`" + `/workflows` + "`" + ` TUI panel to inspect or control runs.
- Write plain async JavaScript (no ` + "`" + `import` + "`" + `/` + "`" + `require` + "`" + `, no Markdown fences). Available globals: ` + "`" + `meta` + "`" + `, ` + "`" + `phase` + "`" + `, ` + "`" + `log` + "`" + `, ` + "`" + `agent` + "`" + `, ` + "`" + `parallel` + "`" + `, ` + "`" + `pipeline` + "`" + `, ` + "`" + `workflow` + "`" + `, ` + "`" + `args` + "`" + `, ` + "`" + `cwd` + "`" + `, ` + "`" + `budget` + "`" + `, and ` + "`" + `JSON` + "`" + `.
- Start with ` + "`" + `meta({ name, description, phases, exampleArgs })` + "`" + `. Use a kebab-case name, a one-line description, unique phase titles, and a JSON-safe exampleArgs object whose keys match the input read from ` + "`" + `args` + "`" + `. When phases are declared, every ` + "`" + `phase(title)` + "`" + ` call and ` + "`" + `opts.phase` + "`" + ` value must use one of those titles. Then ` + "`" + `await` + "`" + ` at least one ` + "`" + `agent()` + "`" + ` and end the script with ` + "`" + `return <result>` + "`" + `.
- ` + "`" + `await agent(prompt, opts)` + "`" + ` forks one subagent and returns its text, or a validated object when ` + "`" + `opts.schema` + "`" + ` (a JSON Schema) is set. It returns ` + "`" + `null` + "`" + ` when skipped by a limit/budget — guard with ` + "`" + `if (x)` + "`" + ` or ` + "`" + `.filter(Boolean)` + "`" + `. The script coordinates only; do real repository work inside ` + "`" + `agent()` + "`" + ` tasks with explicit ` + "`" + `tools` + "`" + ` and ` + "`" + `permissionMode` + "`" + `.
- ` + "`" + `await parallel([() => agent(...), ...])` + "`" + ` runs thunks concurrently (barrier, results in order). ` + "`" + `await pipeline(items, stage1, stage2, ...)` + "`" + ` runs each item through every stage independently with no barrier; each stage receives ` + "`" + `(prevResult, originalItem, index)` + "`" + `. Default to ` + "`" + `pipeline` + "`" + `; reach for ` + "`" + `parallel` + "`" + ` only when you truly need all results at once. Set ` + "`" + `opts.phase` + "`" + ` inside stages so agents group correctly. Pass context between stages through the prompt string (use ` + "`" + `JSON.stringify` + "`" + ` for structured data).
- Minimal shape:
  ` + "`" + `meta({ name: "review-files", description: "Review changed files.", phases: [{ title: "Review" }], exampleArgs: { files: ["pkg/a.go"] } });` + "`" + `
  ` + "`" + `phase("Review");` + "`" + `
  ` + "`" + `const files = args.files || [];` + "`" + `
  ` + "`" + `const out = await pipeline(files, (f) => agent("Review " + f, { label: "review:" + f, tools: ["read", "grep"], permissionMode: "read-only" }));` + "`" + `
  ` + "`" + `return out.filter(Boolean);` + "`" + `
- For long-running or reusable runs, prefer ` + "`" + `async: true` + "`" + ` and tell the user to inspect or manage progress with ` + "`" + `/workflows` + "`" + `.`

// MemoryProvider supplies the persistent memory context block. *MemoryStore in
// the parent package satisfies this; the interface keeps this package free of a
// dependency back on coding_agent.
type MemoryProvider interface {
	GetMemoryContext() string
}

// Builder constructs the system prompt from multiple sources.
type Builder struct {
	customPrompt  string
	tools         []types.Tool
	contextFiles  []string
	skillsPrompt  string
	appendPrompts []string
	cwd           string
	memory        MemoryProvider
	model         *types.Model
	modeBlocks    []string
}

// NewBuilder creates a new system prompt builder bound to a working directory.
func NewBuilder(cwd string) *Builder {
	return &Builder{cwd: cwd}
}

// SetCwd updates the working directory rendered in the environment section.
func (b *Builder) SetCwd(cwd string) *Builder {
	b.cwd = cwd
	return b
}

// SetCustomPrompt sets a custom base prompt (replaces the default).
func (b *Builder) SetCustomPrompt(prompt string) *Builder {
	b.customPrompt = prompt
	return b
}

// SetTools sets the active tools used to select tool-specific guidance.
// Tool schemas are sent through the provider request, not the system prompt.
func (b *Builder) SetTools(tools []types.Tool) *Builder {
	b.tools = tools
	return b
}

// AddContextFile adds a context file path to be loaded.
func (b *Builder) AddContextFile(path string) *Builder {
	b.contextFiles = append(b.contextFiles, path)
	return b
}

// SetContextFiles replaces the context files loaded into the prompt.
func (b *Builder) SetContextFiles(paths []string) *Builder {
	b.contextFiles = append([]string(nil), paths...)
	return b
}

// SetSkillsPrompt sets the pre-formatted skills prompt (XML format per Agent Skills spec).
func (b *Builder) SetSkillsPrompt(prompt string) *Builder {
	b.skillsPrompt = prompt
	return b
}

// AppendPrompt adds additional prompt text from settings or extensions.
func (b *Builder) AppendPrompt(prompt string) *Builder {
	b.appendPrompts = append(b.appendPrompts, prompt)
	return b
}

// SetMemoryProvider sets the persistent memory source.
func (b *Builder) SetMemoryProvider(provider MemoryProvider) *Builder {
	b.memory = provider
	return b
}

// SetModel sets the model currently connected to the session.
func (b *Builder) SetModel(model *types.Model) *Builder {
	b.model = model
	return b
}

// SetModeBlocks replaces the active-mode blocks (e.g. plan mode, worktree)
// appended after the environment section. Passing nil clears them, so callers
// can re-set the current set on every prompt refresh.
func (b *Builder) SetModeBlocks(blocks []string) *Builder {
	b.modeBlocks = blocks
	return b
}

// Build constructs the final system prompt.
func (b *Builder) Build() string {
	var parts []string

	// 1. Base prompt
	basePrompt := b.customPrompt
	if basePrompt == "" {
		basePrompt = defaultSystemPrompt
	}
	parts = append(parts, basePrompt)

	remainingContextBudget := maxTotalContextBytes
	seenPaths := make(map[string]struct{})
	appendContext := func(label, path string) {
		clean := filepath.Clean(path)
		if _, ok := seenPaths[clean]; ok {
			return
		}
		seenPaths[clean] = struct{}{}
		content, used := b.loadContextFile(path, min(maxContextFileBytes, remainingContextBudget))
		if content == "" || used == 0 {
			return
		}
		remainingContextBudget -= used
		parts = append(parts, fmt.Sprintf("# Context: %s\n%s", label, content))
	}

	// 2. Context files (AGENTS.md, .agents.md, etc.)
	for _, path := range b.contextFiles {
		if remainingContextBudget <= 0 {
			break
		}
		appendContext(filepath.Base(path), path)
	}

	// Auto-discover standard context files
	bootstrapFiles := []string{
		"AGENTS.md",
		"SOUL.md",
		"USER.md",
		"IDENTITY.md",
		".agents.md",
	}

	for _, name := range bootstrapFiles {
		if remainingContextBudget <= 0 {
			break
		}
		path := filepath.Join(b.cwd, name)
		appendContext(name, path)
	}

	// 3. Append prompts
	if len(b.appendPrompts) > 0 {
		parts = append(parts, b.appendPrompts...)
	}

	// Keep filesystem- and runtime-dependent sections after the stable prefix.
	// 4. Skill descriptions (XML format per Agent Skills spec)
	if b.skillsPrompt != "" {
		parts = append(parts, b.skillsPrompt)
	}

	// 5. Tool-specific guidance. Tool schemas themselves stay in the provider's
	// tools field so they are not duplicated in the system prompt.
	if hasToolNamed(b.tools, "workflow") {
		parts = append(parts, dynamicWorkflowPrompt)
	}

	// 6. Keep date and cwd after shared skills and tool guidance for prefix reuse.
	envLines := []string{
		"# Environment",
		fmt.Sprintf("- Current date: %s", time.Now().Format("2006-01-02")),
		fmt.Sprintf("- Working directory: %s", b.cwd),
	}
	if b.model != nil && b.model.ID != "" {
		connectedModel := b.model.ID
		if b.model.ProviderID != "" {
			connectedModel = b.model.ProviderID + "/" + connectedModel
		}
		envLines = append(envLines, fmt.Sprintf("- Connected model: %s", connectedModel))
		if b.model.Name != "" && b.model.Name != b.model.ID {
			envLines = append(envLines, fmt.Sprintf("- Connected model display name: %s", b.model.Name))
		}
	}
	parts = append(parts, strings.Join(envLines, "\n"))

	// 7. Memory Context
	if b.memory != nil {
		memCtx := b.memory.GetMemoryContext()
		if memCtx != "" {
			if len(memCtx) > MaxMemoryContextBytes {
				memCtx = truncateWithNotice(memCtx, MaxMemoryContextBytes, "memory context")
			}
			parts = append(parts, memCtx)
		}
	}

	// 8. Active-mode blocks (plan mode, worktree).
	parts = append(parts, b.modeBlocks...)

	// 9. Keep the default response-language contract last. Tool descriptions,
	// repository context, memory, and mode instructions are commonly English;
	// placing this after them prevents those inputs from changing the language
	// of progress messages emitted around tool calls.
	if b.customPrompt == "" {
		parts = append(parts, responseLanguageConstraint)
	}

	return strings.Join(parts, sectionSeparator)
}

func hasToolNamed(tools []types.Tool, name string) bool {
	for _, tool := range tools {
		if tool != nil && tool.Name() == name {
			return true
		}
	}
	return false
}

func (b *Builder) loadContextFile(path string, maxBytes int) (string, int) {
	if maxBytes <= 0 {
		return "", 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0
	}
	content := strings.TrimSpace(string(data))
	if content == "" {
		return "", 0
	}
	if len(content) > maxBytes {
		content = truncateWithNotice(content, maxBytes, filepath.Base(path))
	}
	return content, len(content)
}

func truncateWithNotice(content string, maxBytes int, label string) string {
	if maxBytes <= 0 || len(content) <= maxBytes {
		return content
	}
	const ellipsis = "\n\n...[truncated for context budget]"
	keep := maxBytes - len(ellipsis)
	if keep < 0 {
		keep = 0
	}
	content = strings.TrimSpace(content[:keep])
	if label != "" {
		return content + ellipsis + " (" + label + ")"
	}
	return content + ellipsis
}
