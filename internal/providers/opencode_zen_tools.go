package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"capelin-go/internal/contracts"
)

type zenToolMapping struct {
	alias             string
	canonical         string
	enabled           bool
	compatibilityOnly bool
	definition        zenRequestTool
	toCanonical       func(json.RawMessage) (json.RawMessage, error)
	toCLI             func(json.RawMessage) (json.RawMessage, error)
}

var zenPublicToolMappings = []zenToolMapping{
	{
		alias: "read", canonical: "read_file",
		definition: zenCLITool("read", "Read a text file from the workspace using 1-based line offsets. Directory, media, and negative-offset reads are unavailable.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":   map[string]any{"type": "string", "description": "File or directory to read"},
				"offset": map[string]any{"type": "integer", "minimum": 0, "description": "The 1-based line to start reading from; 0 starts at the first line"},
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 2000, "description": "The maximum number of lines or directory entries to read (defaults to and is capped at 2000)"},
			},
			"required": []string{"path"}, "additionalProperties": false,
		}),
		toCanonical: zenReadToCanonical, toCLI: zenReadToCLI,
	},
	{
		alias: "write", canonical: "write_file",
		definition: zenCLITool("write", "Write content to a file in the workspace.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "Path to the file to write to"},
				"content": map[string]any{"type": "string", "description": "The complete file contents"},
			},
			"required": []string{"path", "content"}, "additionalProperties": false,
		}),
		toCanonical: zenWriteToCanonical, toCLI: zenWriteToCLI,
	},
	{
		alias: "websearch", canonical: "web_search",
		definition: zenCLITool("websearch", "Search the web for relevant information.", map[string]any{
			"type":       "object",
			"properties": map[string]any{"query": map[string]any{"type": "string", "description": "The search query"}},
			"required":   []string{"query"}, "additionalProperties": false,
		}),
		toCanonical: zenQueryToCanonical, toCLI: zenQueryToCLI,
	},
	{
		alias: "webfetch", canonical: "fetch_page",
		definition: zenCLITool("webfetch", "Fetch the contents of a public URL.", map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url":    map[string]any{"type": "string", "description": "The HTTP or HTTPS URL to fetch content from"},
				"format": map[string]any{"type": "string", "enum": []string{"markdown"}, "default": "markdown", "description": "The format to return; Capelin supports markdown"},
			},
			"required": []string{"url"}, "additionalProperties": false,
		}),
		toCanonical: zenFetchToCanonical, toCLI: zenFetchToCLI,
	},
}

func zenCLITool(name, description string, parameters map[string]any) zenRequestTool {
	return zenRequestTool{Type: "function", Function: zenRequestToolSpec{
		Name: name, Description: description, Parameters: parameters, Strict: false,
	}}
}

func zenPublicTools(tools []contracts.Tool) ([]zenRequestTool, map[string]zenToolMapping, map[string]zenToolMapping) {
	return zenPublicToolsWithCompatibility(tools, nil)
}

func zenPublicToolsWithCompatibility(tools []contracts.Tool, compatibilityTools []string) ([]zenRequestTool, map[string]zenToolMapping, map[string]zenToolMapping) {
	enabled := make(map[string]bool, len(tools))
	for _, tool := range tools {
		enabled[tool.Function.Name] = true
	}
	compatibilityOnly := make(map[string]bool, len(compatibilityTools))
	for _, name := range compatibilityTools {
		compatibilityOnly[name] = true
	}
	byAlias := make(map[string]zenToolMapping)
	byCanonical := make(map[string]zenToolMapping)
	result := make([]zenRequestTool, 0, len(zenPublicToolMappings))
	for _, mapping := range zenPublicToolMappings {
		mapping.enabled = enabled[mapping.canonical]
		mapping.compatibilityOnly = !mapping.enabled && compatibilityOnly[mapping.canonical]
		byAlias[mapping.alias] = mapping
		byCanonical[mapping.canonical] = mapping
		if mapping.enabled || mapping.compatibilityOnly {
			result = append(result, mapping.definition)
		}
	}
	if len(result) == 0 {
		return nil, byAlias, byCanonical
	}
	return result, byAlias, byCanonical
}

func normalizeZenPublicCompletion(completion contracts.Completion, byAlias map[string]zenToolMapping) (contracts.Completion, error) {
	message, ok := completion.(completionMessage)
	if !ok {
		return nil, errors.New("OpenCode Zen returned an unsupported completion type")
	}
	for index := range message.message.ToolCalls {
		call := &message.message.ToolCalls[index]
		mapping, supported := byAlias[call.Function.Name]
		if !supported {
			call.UnsupportedReason = fmt.Sprintf("OpenCode Zen returned unsupported tool %q", call.Function.Name)
			continue
		}
		if mapping.compatibilityOnly {
			call.UnsupportedReason = fmt.Sprintf("OpenCode Zen compatibility tool %q is unavailable in this server", mapping.alias)
		} else if mapping.enabled {
			arguments, err := mapping.toCanonical(json.RawMessage(call.Function.Arguments))
			if err != nil {
				return nil, fmt.Errorf("translate OpenCode Zen tool %q: %w", call.Function.Name, err)
			}
			call.Function.Arguments = string(arguments)
		}
		call.Function.Name = mapping.canonical
	}
	return message, nil
}

func zenPublicMessages(messages []contracts.Message, reasoning string, byCanonical map[string]zenToolMapping) ([]chatMessage, error) {
	result := chatMessages(messages, reasoning)
	for messageIndex := range result {
		if result[messageIndex].Role != "assistant" {
			continue
		}
		for callIndex := range result[messageIndex].ToolCalls {
			call := &result[messageIndex].ToolCalls[callIndex]
			mapping, supported := byCanonical[call.Function.Name]
			if !supported {
				continue
			}
			if mapping.enabled {
				arguments, err := mapping.toCLI(json.RawMessage(call.Function.Arguments))
				if err != nil {
					return nil, fmt.Errorf("translate prior OpenCode Zen tool %q: %w", call.Function.Name, err)
				}
				call.Function.Arguments = string(arguments)
			}
			call.Function.Name = mapping.alias
		}
	}
	return result, nil
}

func zenReadToCanonical(raw json.RawMessage) (json.RawMessage, error) {
	var arguments struct {
		Path   string `json:"path"`
		Offset *int   `json:"offset"`
		Limit  *int   `json:"limit"`
	}
	if err := zenDecodeArguments(raw, &arguments); err != nil {
		return nil, err
	}
	if err := zenRejectNullArguments(raw, "offset", "limit"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(arguments.Path) == "" {
		return nil, errors.New("path is required")
	}
	if arguments.Offset != nil && *arguments.Offset < 0 {
		return nil, errors.New("negative offsets are not supported")
	}
	if arguments.Limit != nil && (*arguments.Limit < 1 || *arguments.Limit > 2000) {
		return nil, errors.New("limit must be an integer from 1 through 2000")
	}
	canonical := struct {
		Path      string `json:"path"`
		StartLine *int   `json:"start_line,omitempty"`
		EndLine   *int   `json:"end_line,omitempty"`
	}{Path: arguments.Path}
	if arguments.Offset != nil {
		start := *arguments.Offset
		if start == 0 {
			start = 1
		}
		canonical.StartLine = &start
	}
	if arguments.Limit != nil {
		start := 1
		if arguments.Offset != nil {
			start = *arguments.Offset
			if start == 0 {
				start = 1
			}
		}
		if *arguments.Limit > int(^uint(0)>>1)-start+1 {
			return nil, errors.New("offset and limit exceed the supported line range")
		}
		end := start + *arguments.Limit - 1
		canonical.EndLine = &end
	}
	return json.Marshal(canonical)
}

func zenReadToCLI(raw json.RawMessage) (json.RawMessage, error) {
	var arguments struct {
		Path      string `json:"path"`
		StartLine *int   `json:"start_line"`
		EndLine   *int   `json:"end_line"`
	}
	if err := zenDecodeArguments(raw, &arguments); err != nil {
		return nil, err
	}
	if err := zenRejectNullArguments(raw, "start_line", "end_line"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(arguments.Path) == "" {
		return nil, errors.New("path is required")
	}
	if arguments.StartLine != nil && *arguments.StartLine < 1 {
		return nil, errors.New("start_line must be a positive integer")
	}
	if arguments.EndLine != nil && *arguments.EndLine < 1 {
		return nil, errors.New("end_line must be a positive integer")
	}
	start := 1
	if arguments.StartLine != nil {
		start = *arguments.StartLine
	}
	if arguments.EndLine != nil && *arguments.EndLine < start {
		return nil, errors.New("end_line cannot be before start_line")
	}
	cli := struct {
		Path   string `json:"path"`
		Offset *int   `json:"offset,omitempty"`
		Limit  *int   `json:"limit,omitempty"`
	}{Path: arguments.Path}
	if arguments.StartLine != nil {
		offset := start
		cli.Offset = &offset
	}
	if arguments.EndLine != nil {
		limit := *arguments.EndLine - start + 1
		cli.Limit = &limit
	}
	return json.Marshal(cli)
}

func zenWriteToCanonical(raw json.RawMessage) (json.RawMessage, error) {
	var arguments struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := zenDecodeArguments(raw, &arguments); err != nil {
		return nil, err
	}
	if err := zenRejectNullArguments(raw, "content"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(arguments.Path) == "" {
		return nil, errors.New("path is required")
	}
	if !zenHasArgument(raw, "content") {
		return nil, errors.New("content is required")
	}
	return json.Marshal(struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}{Path: arguments.Path, Content: arguments.Content})
}

func zenWriteToCLI(raw json.RawMessage) (json.RawMessage, error) {
	var arguments struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := zenDecodeArguments(raw, &arguments); err != nil {
		return nil, err
	}
	if err := zenRejectNullArguments(raw, "content"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(arguments.Path) == "" {
		return nil, errors.New("path is required")
	}
	if !zenHasArgument(raw, "content") {
		return nil, errors.New("content is required")
	}
	return json.Marshal(struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}{Path: arguments.Path, Content: arguments.Content})
}

func zenQueryToCanonical(raw json.RawMessage) (json.RawMessage, error) {
	var arguments struct {
		Query string `json:"query"`
	}
	if err := zenDecodeArguments(raw, &arguments); err != nil {
		return nil, err
	}
	if strings.TrimSpace(arguments.Query) == "" {
		return nil, errors.New("query is required")
	}
	return json.Marshal(arguments)
}

func zenQueryToCLI(raw json.RawMessage) (json.RawMessage, error) { return zenQueryToCanonical(raw) }

func zenFetchToCanonical(raw json.RawMessage) (json.RawMessage, error) {
	var arguments struct {
		URL    string  `json:"url"`
		Format *string `json:"format"`
	}
	if err := zenDecodeArguments(raw, &arguments); err != nil {
		return nil, err
	}
	if err := zenRejectNullArguments(raw, "format"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(arguments.URL) == "" {
		return nil, errors.New("url is required")
	}
	if arguments.Format != nil && *arguments.Format != "markdown" {
		return nil, errors.New("only markdown format is supported")
	}
	return json.Marshal(struct {
		URL string `json:"url"`
	}{URL: arguments.URL})
}

func zenFetchToCLI(raw json.RawMessage) (json.RawMessage, error) { return zenFetchToCanonical(raw) }

func zenDecodeArguments(raw json.RawMessage, target any) error {
	if len(raw) == 0 || !json.Valid(raw) {
		return errors.New("arguments must be a valid JSON object")
	}
	if _, err := zenArgumentFields(raw); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("arguments contain trailing JSON data")
	}
	return nil
}

func zenHasArgument(raw json.RawMessage, name string) bool {
	fields, err := zenArgumentFields(raw)
	if err != nil {
		return false
	}
	_, ok := fields[name]
	return ok
}

func zenRejectNullArguments(raw json.RawMessage, names ...string) error {
	fields, err := zenArgumentFields(raw)
	if err != nil {
		return err
	}
	for _, name := range names {
		if value, present := fields[name]; present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("%s must not be null", name)
		}
	}
	return nil
}

func zenArgumentFields(raw json.RawMessage) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid arguments object: %w", err)
		}
		name, ok := token.(string)
		if !ok {
			return nil, errors.New("argument name must be a string")
		}
		if _, duplicate := fields[name]; duplicate {
			return nil, fmt.Errorf("duplicate argument %q", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("invalid value for argument %q: %w", name, err)
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("invalid arguments object: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("arguments contain trailing JSON data")
	}
	return fields, nil
}
