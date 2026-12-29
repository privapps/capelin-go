package providers

import (
	_ "embed"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"capelin-go/internal/contracts"
)

// The template is OpenCode v2.5.1's system prompt, pinned from
// packages/core/src/session/runner/prompt/system.txt. Capelin renders only the
// tool guidance needed for the capabilities it actually sends.
//
//go:embed opencode_zen_system_prompt.txt
var openCodeZenSystemPromptTemplate string

// This is the full OpenCode CLI system message captured for Mimo v2.6 from the
// Capelin worktree. It replaces the caller's system messages for anonymous
// public-token requests; the snapshot includes model, workspace, and project
// guidance and must be refreshed when those change.
//
//go:embed opencode_zen_public_system_prompt.txt
var openCodeZenPublicSystemPrompt string

const capelinOpenCodeZenPublicToolGuidance = `# Capelin Tool Availability
This request uses Capelin's direct tool-calling interface. The tools provided with this request are authoritative and override earlier instructions in this message that describe or ask you to use unavailable tools. Call only provided tools, using their exact names and schemas. If the task needs a tool that is not provided, explain that it is unavailable instead of calling it. The OpenCode 'search', 'execute', and 'skill' tools described above are unavailable here; do not call them. For web searches, use Capelin's 'websearch' tool when it is provided.`

func openCodeZenSystemPrompt(tools []contracts.Tool) string {
	available := make(map[string]bool, len(tools))
	for _, tool := range tools {
		available[tool.Function.Name] = true
	}
	var guidance []string
	if available["execute_program"] {
		guidance = append(guidance,
			"- Prefer Capelin's dedicated tools over execute_program; fall back to execute_program when a tool cannot do what you need.",
			"- Do not chain shell commands with separators like `echo \"====\";` or `printf '---'`; the output becomes noisy in a way that makes the user's side of the conversation worse.",
		)
	}
	if available["write_file"] {
		instruction := "- Use write_file to create files or completely replace their content."
		if available["edit_file"] {
			instruction += " Prefer edit_file for targeted changes."
		}
		guidance = append(guidance, instruction)
	}
	if available["edit_file"] {
		guidance = append(guidance,
			"- Use edit_file for targeted changes to existing text files. It replaces the exact text in `oldString` with `newString`, and the values must differ. By default, `oldString` must occur exactly once. If it occurs multiple times, include more surrounding context to make it unique or set `replaceAll` to true to replace every occurrence.",
		)
	}
	return strings.ReplaceAll(openCodeZenSystemPromptTemplate, "${OPENCODE_TOOL_GUIDANCE}", strings.Join(guidance, "\n"))
}

func withOpenCodeZenSystemPrompt(messages []chatMessage, tools []contracts.Tool) []chatMessage {
	const openCodePromptPrefix = "You are an AI agent running in OpenCode, a coding agent harness."
	for index := range messages {
		if messages[index].Role != "system" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(messages[index].Content), openCodePromptPrefix) {
			return messages
		}
		messages[index].Content = openCodeZenSystemPrompt(tools) + "\n\n" + messages[index].Content
		return messages
	}
	return append([]chatMessage{{Role: "system", Content: openCodeZenSystemPrompt(tools)}}, messages...)
}

func withOpenCodeZenPublicSystemPrompt(messages []chatMessage, modelName, modelID, workspaceRoot string) []chatMessage {
	return withOpenCodeZenPublicSystemPromptAt(messages, modelName, modelID, workspaceRoot, time.Now())
}

func withOpenCodeZenPublicSystemPromptAt(messages []chatMessage, modelName, modelID, workspaceRoot string, now time.Time) []chatMessage {
	if modelName = zenModelPromptValue(modelName); modelName == "" {
		modelName = zenModelPromptValue(modelID)
	}
	if modelID = zenModelPromptValue(modelID); modelID == "" {
		modelID = modelName
	}
	modelSection := "# Your Model\n- Name: Mimo v2.6 Flash Free\n- Provider ID: opencode\n- Model ID: mimo-v2.6-flash-free"
	replacement := "# Your Model\n- Name: " + modelName + "\n- Provider ID: opencode\n- Model ID: " + modelID
	prompt := strings.Replace(openCodeZenPublicSystemPrompt, modelSection, replacement, 1)
	prompt = zenCurrentDatePattern.ReplaceAllLiteralString(prompt, "Today's date: "+now.UTC().Format("Mon Jan 2 2006"))
	workingDirectory, err := os.Getwd()
	if err != nil {
		workingDirectory = ""
	}
	if workspaceRoot = zenWorkspacePath(workspaceRoot); workspaceRoot == "" {
		workspaceRoot = workingDirectory
	}
	prompt = zenWorkspaceFieldPattern.ReplaceAllLiteralString(prompt, "  Working directory: "+zenPromptPath(workingDirectory))
	prompt = zenWorkspaceRootPattern.ReplaceAllLiteralString(prompt, "  Workspace root folder: "+zenPromptPath(workspaceRoot))
	prompt = zenWorkspaceRepoPattern.ReplaceAllLiteralString(prompt, "  Is directory a git repo: "+zenWorkspaceRepoValue(workspaceRoot))
	prompt += "\n\n" + capelinOpenCodeZenPublicToolGuidance
	result := make([]chatMessage, 0, len(messages)+1)
	result = append(result, chatMessage{Role: "system", Content: prompt})
	for _, message := range messages {
		if message.Role != "system" {
			result = append(result, message)
		}
	}
	return result
}

var (
	zenCurrentDatePattern    = regexp.MustCompile(`(?m)^Today's date: .*`)
	zenWorkspaceFieldPattern = regexp.MustCompile(`(?m)^  Working directory: .*`)
	zenWorkspaceRootPattern  = regexp.MustCompile(`(?m)^  Workspace root folder: .*`)
	zenWorkspaceRepoPattern  = regexp.MustCompile(`(?m)^  Is directory a git repo: .*`)
)

func zenWorkspacePath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return filepath.Clean(value)
	}
	return filepath.Clean(absolute)
}

func zenPromptPath(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "\r", " "), "\n", " ")
}

func zenWorkspaceRepoValue(root string) string {
	if root == "" {
		return "no"
	}
	for _, marker := range []string{".git", ".hg"} {
		if _, err := os.Stat(filepath.Join(root, marker)); err == nil {
			return "yes"
		}
	}
	return "no"
}

func zenModelPromptValue(value string) string {
	var result strings.Builder
	for _, char := range value {
		if char == '\n' || char == '\r' || char == '\t' {
			result.WriteByte(' ')
			continue
		}
		if char < 0x20 || char == 0x7f {
			continue
		}
		result.WriteRune(char)
		if result.Len() >= 200 {
			break
		}
	}
	return strings.TrimSpace(result.String())
}
