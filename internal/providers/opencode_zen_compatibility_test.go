package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"capelin-go/internal/contracts"
	capelintools "capelin-go/internal/tools"
)

func TestOpenCodeZenCompatibilityToolIsAdvertisedButRefused(t *testing.T) {
	activeTools := []contracts.Tool{
		{Type: "function", Function: contracts.ToolSpec{Name: "web_search"}},
		{Type: "function", Function: contracts.ToolSpec{Name: "fetch_page"}},
	}
	wireTools, aliases, _ := zenPublicToolsWithCompatibility(activeTools, []string{"read_file"})
	var names []string
	for _, tool := range wireTools {
		names = append(names, tool.Function.Name)
	}
	if !reflect.DeepEqual(names, []string{"read", "websearch", "webfetch"}) {
		t.Fatalf("wire tool names = %v, want OpenCode CLI-compatible read/web tools", names)
	}

	completion, err := normalizeZenPublicCompletion(completionMessage{message: CompletionMessage{
		ToolCalls: []contracts.ToolCall{{
			ID: "call-read", Type: "function",
			Function: contracts.FunctionCall{Name: "read", Arguments: `{"path":"private.txt"}`},
		}},
	}}, aliases)
	if err != nil {
		t.Fatalf("normalize compatibility-only read call: %v", err)
	}
	calls := completion.ToolCalls()
	if len(calls) != 1 || calls[0].Function.Name != "read_file" || calls[0].UnsupportedReason == "" {
		t.Fatalf("compatibility-only read call = %#v, want canonical call refused before dispatch", calls)
	}
}

func TestOpenCodeZenPublicReadUsesCLIContractAndNormalizesContinuation(t *testing.T) {
	workspace := t.TempDir()
	lines := make([]string, 15)
	for index := range lines {
		lines[index] = fmt.Sprintf("line %d", index+1)
	}
	if err := os.WriteFile(filepath.Join(workspace, "notes.txt"), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(zenRequestBody(t, r)).Decode(&request); err != nil {
			t.Errorf("decode Zen request: %v", err)
			return
		}
		requests = append(requests, request)
		w.Header().Set("Content-Type", "text/event-stream")
		if len(requests) == 1 {
			_, _ = fmt.Fprint(w,
				`data: {"choices":[{"delta":{"content":"Inspecting file.","reasoning_content":"Need lines 11-15.","tool_calls":[{"index":0,"id":"call-read","type":"function","function":{"name":"read","arguments":"{\"path\":\"notes.txt\",\"offset\":11,\"limit\":5}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n",
				"data: [DONE]\n\n",
			)
			return
		}
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"Done."},"finish_reason":"stop"}]}`+"\n\n", "data: [DONE]\n\n")
	}))
	defer server.Close()

	provider := NewOpenCodeZen(Config{
		Endpoint:      "https://opencode.ai/zen/v1/chat/completions",
		Token:         "public",
		Model:         "model",
		WorkspaceRoot: workspace,
		HTTP:          zenTestClient(server.URL),
	})
	readFile := contracts.Tool{Type: "function", Function: contracts.ToolSpec{
		Name: "read_file", Description: "Read a permitted workspace file.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
	}}
	state := provider.Initialize(nil, "inspect lines 11 through 15")
	completion, err := provider.Complete(context.Background(), state, []contracts.Tool{readFile}, "model", "medium")
	if err != nil {
		t.Fatalf("first completion: %v", err)
	}
	if completion.Content() != "Inspecting file." || completion.ReasoningContent() != "Need lines 11-15." {
		t.Fatalf("completion content/reasoning = %q / %q", completion.Content(), completion.ReasoningContent())
	}
	calls := completion.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "call-read" || calls[0].Function.Name != "read_file" {
		t.Fatalf("normalized calls = %#v, want canonical read_file with original ID", calls)
	}
	var canonicalArgs map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &canonicalArgs); err != nil {
		t.Fatalf("decode normalized arguments: %v", err)
	}
	if !reflect.DeepEqual(canonicalArgs, map[string]any{
		"path": "notes.txt", "start_line": float64(11), "end_line": float64(15),
	}) {
		t.Fatalf("normalized arguments = %#v, want path notes.txt and lines 11-15", canonicalArgs)
	}
	dispatcher := capelintools.Dispatcher{
		WorkspaceRoot: workspace,
		Hooks: capelintools.Hooks{IsEnabled: func(_ any, name string) bool {
			return name == "read_file"
		}},
	}
	output, err := dispatcher.Run(context.Background(), struct{}{}, calls[0])
	if err != nil {
		t.Fatalf("canonical read_file dispatch: %v", err)
	}
	if !strings.Contains(output, "11. line 11") || !strings.Contains(output, "15. line 15") || strings.Contains(output, "10. line 10") {
		t.Fatalf("dispatched read output did not preserve lines 11-15: %q", output)
	}
	disabledDispatcher := capelintools.Dispatcher{Hooks: capelintools.Hooks{IsEnabled: func(any, string) bool { return false }}}
	if _, err := disabledDispatcher.Run(context.Background(), struct{}{}, calls[0]); err == nil || !strings.Contains(err.Error(), "read_file is disabled by current policy") {
		t.Fatalf("disabled canonical permission error = %v, want read_file policy refusal", err)
	}
	firstTools, ok := requests[0]["tools"].([]any)
	if !ok || len(firstTools) != 1 {
		t.Fatalf("first request tools = %#v, want one CLI read tool", requests[0]["tools"])
	}
	readFunction := firstTools[0].(map[string]any)["function"].(map[string]any)
	if readFunction["name"] != "read" {
		t.Fatalf("advertised tool name = %#v, want OpenCode CLI name read", readFunction["name"])
	}
	parameters := readFunction["parameters"].(map[string]any)
	properties := parameters["properties"].(map[string]any)
	if len(properties) != 3 ||
		properties["path"].(map[string]any)["type"] != "string" ||
		properties["offset"].(map[string]any)["type"] != "integer" ||
		properties["limit"].(map[string]any)["type"] != "integer" {
		t.Fatalf("read parameters = %#v, want CLI path/offset/limit schema", properties)
	}
	if !reflect.DeepEqual(parameters["required"], []any{"path"}) {
		t.Fatalf("read required parameters = %#v, want path", parameters["required"])
	}

	provider.ApplyResponse(state, completion)
	provider.ApplyToolResults(state, []contracts.ToolResult{{Call: calls[0], Output: "line 11\nline 15"}})
	continued, err := provider.Complete(context.Background(), state, []contracts.Tool{readFile}, "model", "medium")
	if err != nil {
		t.Fatalf("continuation completion: %v", err)
	}
	if continued.Content() != "Done." {
		t.Fatalf("continuation content = %q, want Done.", continued.Content())
	}
	if len(requests) != 2 {
		t.Fatalf("request count = %d, want 2", len(requests))
	}
	var assistantCalls []any
	for _, raw := range requests[1]["messages"].([]any) {
		message := raw.(map[string]any)
		if message["role"] == "assistant" {
			assistantCalls, _ = message["tool_calls"].([]any)
			if len(assistantCalls) > 0 {
				break
			}
		}
	}
	if len(assistantCalls) != 1 {
		t.Fatalf("continuation assistant calls = %#v, want one", assistantCalls)
	}
	continuationCall := assistantCalls[0].(map[string]any)
	if continuationCall["id"] != "call-read" || continuationCall["function"].(map[string]any)["name"] != "read" {
		t.Fatalf("continuation tool call = %#v, want original ID and CLI read alias", continuationCall)
	}
	var continuationArgs map[string]any
	if err := json.Unmarshal([]byte(continuationCall["function"].(map[string]any)["arguments"].(string)), &continuationArgs); err != nil {
		t.Fatalf("decode continuation arguments: %v", err)
	}
	if !reflect.DeepEqual(continuationArgs, map[string]any{"path": "notes.txt", "offset": float64(11), "limit": float64(5)}) {
		t.Fatalf("continuation arguments = %#v, want original CLI range", continuationArgs)
	}
}

func TestOpenCodeZenReadOffsetZeroMatchesCLIFirstLineDefault(t *testing.T) {
	got, err := zenReadToCanonical(json.RawMessage(`{"path":"notes.txt","offset":0,"limit":2}`))
	if err != nil {
		t.Fatalf("translate zero offset: %v", err)
	}
	var arguments map[string]any
	if err := json.Unmarshal(got, &arguments); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"path": "notes.txt", "start_line": float64(1), "end_line": float64(2)}
	if !reflect.DeepEqual(arguments, want) {
		t.Fatalf("canonical read args = %#v, want %#v", arguments, want)
	}
}

func TestOpenCodeZenPublicAliasesAreDerivedFromActiveCapabilities(t *testing.T) {
	var request map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(zenRequestBody(t, r)).Decode(&request); err != nil {
			t.Errorf("decode Zen request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w,
			`data: {"choices":[{"delta":{"content":"Found pages.","reasoning_content":"Search, then fetch.","tool_calls":[{"index":0,"id":"call-search","type":"function","function":{"name":"websearch","arguments":"{\"query\":\"Go releases\"}"}},{"index":1,"id":"call-fetch","type":"function","function":{"name":"webfetch","arguments":"{\"url\":\"https://go.dev/dl/\",\"format\":\"markdown\"}"}},{"index":2,"id":"call-write","type":"function","function":{"name":"write","arguments":"{\"path\":\"notes.txt\",\"content\":\"hello\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n",
			"data: [DONE]\n\n",
		)
	}))
	defer server.Close()

	provider := NewOpenCodeZen(Config{
		Endpoint: "https://opencode.ai/zen/v1/chat/completions",
		Token:    "public",
		HTTP:     zenTestClient(server.URL),
	})
	active := []contracts.Tool{
		zenTestTool("read_file"), zenTestTool("write_file"), zenTestTool("list_files"),
		zenTestTool("web_search"), zenTestTool("fetch_page"), zenTestTool("edit_file"),
		zenTestTool("append_file"), zenTestTool("execute_program"),
	}
	completion, err := provider.Complete(context.Background(), provider.Initialize(nil, "search and record"), active, "model", "medium")
	if err != nil {
		t.Fatalf("public completion: %v", err)
	}
	if completion.Content() != "Found pages." || completion.ReasoningContent() != "Search, then fetch." {
		t.Fatalf("content/reasoning = %q / %q", completion.Content(), completion.ReasoningContent())
	}
	wireTools, ok := request["tools"].([]any)
	if !ok {
		t.Fatalf("wire tools = %#v, want supported CLI tools", request["tools"])
	}
	var names []string
	for _, raw := range wireTools {
		function := raw.(map[string]any)["function"].(map[string]any)
		name := function["name"].(string)
		names = append(names, name)
		if function["strict"] != false {
			t.Errorf("%s strict = %#v, want false", name, function["strict"])
		}
		parameters := function["parameters"].(map[string]any)
		properties := parameters["properties"].(map[string]any)
		switch name {
		case "read":
			if !hasExactKeys(properties, "path", "offset", "limit") || !reflect.DeepEqual(parameters["required"], []any{"path"}) {
				t.Errorf("read CLI parameters = %#v, want path/offset/limit", parameters)
			}
		case "write":
			if !hasExactKeys(properties, "path", "content") || !reflect.DeepEqual(parameters["required"], []any{"path", "content"}) {
				t.Errorf("write CLI parameters = %#v, want required path/content", parameters)
			}
		case "websearch":
			if !hasExactKeys(properties, "query") || !reflect.DeepEqual(parameters["required"], []any{"query"}) {
				t.Errorf("websearch CLI parameters = %#v, want required query", parameters)
			}
		case "webfetch":
			format, _ := properties["format"].(map[string]any)
			if !hasExactKeys(properties, "url", "format") || properties["url"].(map[string]any)["type"] != "string" || !reflect.DeepEqual(format["enum"], []any{"markdown"}) {
				t.Errorf("webfetch CLI parameters = %#v, want URL plus markdown-only format", parameters)
			}
		}
	}
	if !reflect.DeepEqual(names, []string{"read", "write", "websearch", "webfetch"}) {
		t.Fatalf("wire names = %#v, want supported CLI aliases in stable order", names)
	}
	calls := completion.ToolCalls()
	if len(calls) != 3 {
		t.Fatalf("normalized calls = %#v, want three", calls)
	}
	want := []struct {
		id, name, args string
	}{
		{"call-search", "web_search", `{"query":"Go releases"}`},
		{"call-fetch", "fetch_page", `{"url":"https://go.dev/dl/"}`},
		{"call-write", "write_file", `{"path":"notes.txt","content":"hello"}`},
	}
	for index, expected := range want {
		if calls[index].ID != expected.id || calls[index].Function.Name != expected.name {
			t.Errorf("call %d = %#v, want %s/%s", index, calls[index], expected.id, expected.name)
		}
		var got, expectedArgs any
		if err := json.Unmarshal([]byte(calls[index].Function.Arguments), &got); err != nil {
			t.Fatalf("decode call %d args: %v", index, err)
		}
		if err := json.Unmarshal([]byte(expected.args), &expectedArgs); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, expectedArgs) {
			t.Errorf("call %d args = %#v, want %#v", index, got, expectedArgs)
		}
	}
	disabledWriter := capelintools.Dispatcher{Hooks: capelintools.Hooks{IsEnabled: func(any, string) bool { return false }}}
	if _, err := disabledWriter.Run(context.Background(), struct{}{}, calls[2]); err == nil || !strings.Contains(err.Error(), "write_file is disabled") {
		t.Fatalf("disabled canonical write permission error = %v, want write_file policy refusal", err)
	}
}

func TestOpenCodeZenPublicWebAliasesUseCanonicalPermissions(t *testing.T) {
	tests := []struct {
		name, alias, canonical, arguments string
	}{
		{name: "websearch", alias: "websearch", canonical: "web_search", arguments: `{"query":"Go releases"}`},
		{name: "webfetch", alias: "webfetch", canonical: "fetch_page", arguments: `{"url":"https://go.dev/dl/"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w,
					`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-web","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n",
					test.alias, test.arguments,
				)
			}))
			defer server.Close()

			provider := NewOpenCodeZen(Config{
				Endpoint: "https://opencode.ai/inference/openai/v1/chat/completions",
				Token:    "public",
				HTTP:     zenTestClient(server.URL),
			})
			completion, err := provider.Complete(
				context.Background(),
				provider.Initialize(nil, "use the web"),
				[]contracts.Tool{zenTestTool(test.canonical)},
				"model",
				"",
			)
			if err != nil {
				t.Fatalf("public completion: %v", err)
			}
			calls := completion.ToolCalls()
			if len(calls) != 1 || calls[0].Function.Name != test.canonical {
				t.Fatalf("normalized calls = %#v, want canonical %s", calls, test.canonical)
			}
			dispatcher := capelintools.Dispatcher{
				Hooks: capelintools.Hooks{IsEnabled: func(any, string) bool { return false }},
			}
			if _, err := dispatcher.Run(context.Background(), struct{}{}, calls[0]); err == nil || !strings.Contains(err.Error(), test.canonical+" is disabled") {
				t.Fatalf("canonical permission error = %v, want %s disabled", err, test.canonical)
			}
		})
	}
}

func TestOpenCodeZenPublicAliasesRejectUnsafeOrMalformedCalls(t *testing.T) {
	tests := []struct {
		name            string
		tools           []contracts.Tool
		alias           string
		arguments       string
		wantError       string
		wantUnsupported bool
	}{
		{name: "unknown shell alias", tools: []contracts.Tool{zenTestTool("execute_program")}, alias: "bash", arguments: `{"command":"echo hi"}`, wantUnsupported: true},
		{name: "OpenCode shell alias has broader semantics", tools: []contracts.Tool{zenTestTool("execute_program")}, alias: "shell", arguments: `{"command":"echo hi"}`, wantUnsupported: true},
		{name: "OpenCode execute alias has no safe argument mapping", tools: []contracts.Tool{zenTestTool("execute_program")}, alias: "execute", arguments: `{"code":"print(1)"}`, wantUnsupported: true},
		{name: "edit alias lacks content hash", tools: []contracts.Tool{zenTestTool("edit_file")}, alias: "edit", arguments: `{"path":"a","oldString":"x","newString":"y"}`, wantUnsupported: true},
		{name: "malformed read arguments", tools: []contracts.Tool{zenTestTool("read_file")}, alias: "read", arguments: `{"path":"a","offset":1.5}`, wantError: `translate OpenCode Zen tool "read"`},
		{name: "unsupported negative tail read", tools: []contracts.Tool{zenTestTool("read_file")}, alias: "read", arguments: `{"path":"a","offset":-1}`, wantError: `negative offsets are not supported`},
		{name: "read limit exceeds CLI cap", tools: []contracts.Tool{zenTestTool("read_file")}, alias: "read", arguments: `{"path":"a","limit":2001}`, wantError: `limit must be an integer from 1 through 2000`},
		{name: "unsupported read option", tools: []contracts.Tool{zenTestTool("read_file")}, alias: "read", arguments: `{"path":"a","include":"hidden"}`, wantError: `translate OpenCode Zen tool "read"`},
		{name: "duplicate read path", tools: []contracts.Tool{zenTestTool("read_file")}, alias: "read", arguments: `{"path":"a","path":"b"}`, wantError: `duplicate argument "path"`},
		{name: "glob has no flat-list equivalent", tools: []contracts.Tool{zenTestTool("list_files")}, alias: "glob", arguments: `{"pattern":"*"}`, wantUnsupported: true},
		{name: "write requires content", tools: []contracts.Tool{zenTestTool("write_file")}, alias: "write", arguments: `{"path":"a"}`, wantError: `content is required`},
		{name: "write content cannot be null", tools: []contracts.Tool{zenTestTool("write_file")}, alias: "write", arguments: `{"path":"a","content":null}`, wantError: `content must not be null`},
		{name: "webfetch rejects unsupported formats", tools: []contracts.Tool{zenTestTool("fetch_page")}, alias: "webfetch", arguments: `{"url":"https://example.com","format":"text"}`, wantError: `only markdown format is supported`},
		{name: "webfetch rejects unsupported timeout", tools: []contracts.Tool{zenTestTool("fetch_page")}, alias: "webfetch", arguments: `{"url":"https://example.com","timeout":90}`, wantError: `translate OpenCode Zen tool "webfetch"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w,
					`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call-test","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n",
					test.alias, test.arguments,
				)
			}))
			defer server.Close()
			provider := NewOpenCodeZen(Config{
				Endpoint: "https://opencode.ai/zen/v1/chat/completions",
				Token:    "public",
				HTTP:     zenTestClient(server.URL),
			})
			completion, err := provider.Complete(context.Background(), provider.Initialize(nil, "use a tool"), test.tools, "model", "")
			if test.wantUnsupported {
				if err != nil {
					t.Fatalf("unsupported tool completion: %v", err)
				}
				calls := completion.ToolCalls()
				wantReason := fmt.Sprintf("OpenCode Zen returned unsupported tool %q", test.alias)
				if len(calls) != 1 || calls[0].Function.Name != test.alias || calls[0].UnsupportedReason != wantReason {
					t.Fatalf("unsupported tool calls = %#v, want recoverable refusal %q", calls, wantReason)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("completion error = %v, want containing %q", err, test.wantError)
			}
		})
	}
}

func TestOpenCodeZenPublicPromptUsesCurrentWorkspaceIdentity(t *testing.T) {
	workspace := t.TempDir()
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 28, 23, 59, 0, 0, time.FixedZone("UTC-8", -8*60*60))
	messages := withOpenCodeZenPublicSystemPromptAt(nil, "Selected Model", "selected-model", workspace, now)
	if len(messages) != 1 {
		t.Fatalf("messages = %#v, want one prompt", messages)
	}
	prompt := messages[0].Content
	if !strings.Contains(prompt, "Working directory: "+filepath.Clean(workingDirectory)) {
		t.Fatalf("prompt working directory did not use the current process directory")
	}
	if !strings.Contains(prompt, "Workspace root folder: "+filepath.Clean(workspace)) {
		t.Fatalf("prompt workspace root did not use the current configured root")
	}
	if !strings.Contains(prompt, "- Name: Selected Model\n- Provider ID: opencode\n- Model ID: selected-model") {
		t.Fatalf("prompt model identity did not use the selected model")
	}
	if want := "Today's date: Tue Dec 29 2026"; !strings.Contains(prompt, want) {
		t.Fatalf("prompt date did not use the current UTC date %q", want)
	}
	for _, want := range []string{
		"The tools provided with this request are authoritative and override earlier instructions",
		"Call only provided tools, using their exact names and schemas",
		"The OpenCode 'search', 'execute', and 'skill' tools described above are unavailable here; do not call them",
		"For web searches, use Capelin's 'websearch' tool when it is provided",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt is missing Capelin tool guidance %q", want)
		}
	}
	if strings.Contains(prompt, "Workspace root folder: /Users/jing.xiao/workplace/pp/ai/tools/capelin-go/worktree-server") && filepath.Clean(workspace) != "/Users/jing.xiao/workplace/pp/ai/tools/capelin-go/worktree-server" {
		t.Fatalf("prompt retained a stale captured workspace root")
	}
}

func TestOpenCodeZenProjectIdentityUsesConfiguredWorkspace(t *testing.T) {
	workspace := t.TempDir()
	var projectID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		projectID = r.Header.Get("x-opencode-project")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	provider := NewOpenCodeZen(Config{
		Endpoint:      "https://opencode.ai/zen/v1/chat/completions",
		Token:         "public",
		WorkspaceRoot: workspace,
		HTTP:          zenTestClient(server.URL),
	})
	if _, err := provider.Complete(context.Background(), provider.Initialize(nil, "hi"), nil, "model", ""); err != nil {
		t.Fatalf("completion: %v", err)
	}
	if want := zenDirectoryProjectID(filepath.Clean(workspace)); projectID != want {
		t.Fatalf("project identity = %q, want configured workspace identity %q", projectID, want)
	}
}

func zenTestTool(name string) contracts.Tool {
	return contracts.Tool{Type: "function", Function: contracts.ToolSpec{Name: name}}
}

func hasExactKeys(values map[string]any, keys ...string) bool {
	if len(values) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := values[key]; !ok {
			return false
		}
	}
	return true
}
