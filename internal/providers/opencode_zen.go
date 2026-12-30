package providers

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"capelin-go/internal/contracts"
)

// The wire contract below follows opencode-zen-gateway, the standalone Go
// reference for Zen's HTTP protocol. Capelin speaks that protocol directly; it
// never starts or depends on the OpenCode CLI.
const (
	openCodeZenUserAgent = "opencode/latest/2.5.1/cli"
	openCodeZenClient    = "cli"
	openCodeZenAnonymous = "public"
	zenIDRandomChars     = 14
	zenIDCounterMask     = 1<<12 - 1
	// zenGzipThreshold mirrors the gateway: bodies above this size use the
	// faster gzip level.
	zenGzipThreshold = 2 << 20
	// Matches the gateway fallback when the model catalog has no output limit.
	zenDefaultMaxOutputTokens = 32_000
	zenRetryCount             = 10
	zenRetryMax               = 15 * time.Minute
)

const zenIDAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

const zenIDTimeMask uint64 = 1<<48 - 1

var zenIDClock = struct {
	sync.Mutex
	lastMillis  uint64
	counter     uint16
	initialized bool
}{}

// OpenCodeZen adapts the OpenAI-compatible Zen endpoint. It embeds the
// protocol-neutral Chat Completions state behavior while replacing only the
// request/response transport with Zen's required streamed protocol.
type OpenCodeZen struct {
	*ChatCompletions
	projectID        string
	retrySleep       func(context.Context, time.Duration) error
	catalogMu        sync.Mutex
	catalogModels    []zenCatalogModel
	catalogFetchedAt time.Time
}

func NewOpenCodeZen(cfg Config) *OpenCodeZen {
	if cfg.HTTP == nil {
		cfg.HTTP = NewOpenCodeZenHTTPClient(nil)
	}
	projectID := zenProjectID()
	if strings.TrimSpace(cfg.WorkspaceRoot) != "" {
		projectID = zenProjectIDForDirectory(cfg.WorkspaceRoot)
	}
	return &OpenCodeZen{
		ChatCompletions: NewChatCompletions(cfg),
		projectID:       projectID,
		retrySleep:      sleepZenWithContext,
	}
}

type zenRequest struct {
	Model               string           `json:"model"`
	Messages            []chatMessage    `json:"messages"`
	Tools               []zenRequestTool `json:"tools,omitempty"`
	Reasoning           string           `json:"reasoning_effort,omitempty"`
	Stream              bool             `json:"stream"`
	MaxTokens           int              `json:"max_tokens,omitempty"`
	MaxCompletionTokens int              `json:"max_completion_tokens,omitempty"`
	PromptCacheKey      string           `json:"prompt_cache_key,omitempty"`
	StreamOptions       map[string]bool  `json:"stream_options,omitempty"`
}

type zenRequestTool struct {
	Type     string             `json:"type"`
	Function zenRequestToolSpec `json:"function"`
}

type zenRequestToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	Strict      bool           `json:"strict"`
}

type zenStreamChunk struct {
	Choices []struct {
		Delta struct {
			Role             string  `json:"role"`
			Content          *string `json:"content"`
			Reasoning        *string `json:"reasoning"`
			ReasoningContent *string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

func (p *OpenCodeZen) Complete(ctx context.Context, state contracts.TurnState, tools []contracts.Tool, model, reasoning string) (contracts.Completion, error) {
	if model == "" {
		model = p.cfg.Model
	}
	route, err := p.resolveZenRoute(ctx, model)
	if err != nil {
		return nil, err
	}
	sessionID, err := newZenSessionID()
	if err != nil {
		return nil, fmt.Errorf("create OpenCode Zen session ID: %w", err)
	}

	var messages []chatMessage
	var wireTools []zenRequestTool
	var aliases map[string]zenToolMapping
	if isAnonymousZenRequest(p.cfg.Token) {
		var byCanonical map[string]zenToolMapping
		wireTools, aliases, byCanonical = zenPublicToolsWithCompatibility(tools, p.cfg.OpenCodeZenCompatibilityTools)
		messages, err = zenPublicMessages(state.Messages(), reasoning, byCanonical)
		if err != nil {
			return nil, err
		}
		messages = withOpenCodeZenPublicSystemPrompt(messages, route.ModelName, model, p.cfg.WorkspaceRoot)
	} else {
		messages = p.systemMessages(state.Messages(), reasoning, tools, route.ModelName, model)
		wireTools = zenRequestTools(tools)
	}
	req := zenRequest{
		Model:     model,
		Messages:  messages,
		Tools:     wireTools,
		Reasoning: zenReasoningEffort(reasoning),
		Stream:    true,
	}
	maxOutputTokens := zenOpenCodeMaxOutputTokens(route.ContextTokens, route.MaxOutputTokens, zenPromptTokenEstimate(req.Messages, req.Tools))
	if route.MaxTokensField == "max_tokens" {
		req.MaxTokens = maxOutputTokens
	} else {
		req.MaxCompletionTokens = maxOutputTokens
	}
	if route.StreamUsage {
		// The gateway defaults stream_usage to true when the model omits it.
		req.StreamOptions = map[string]bool{"include_usage": true}
	}
	if route.CacheAffinity {
		req.PromptCacheKey = sessionID
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	completion, err := p.completeStream(ctx, route.Endpoint, body, sessionID)
	if err != nil {
		return nil, err
	}
	if isAnonymousZenRequest(p.cfg.Token) {
		return normalizeZenPublicCompletion(completion, aliases)
	}
	return completion, nil
}

func (p *OpenCodeZen) systemMessages(messages []contracts.Message, reasoning string, tools []contracts.Tool, modelName, model string) []chatMessage {
	chat := chatMessages(messages, reasoning)
	if isAnonymousZenRequest(p.cfg.Token) {
		return withOpenCodeZenPublicSystemPrompt(chat, modelName, model, p.cfg.WorkspaceRoot)
	}
	return withOpenCodeZenSystemPrompt(chat, tools)
}

func zenRequestTools(tools []contracts.Tool) []zenRequestTool {
	if tools == nil {
		return nil
	}
	result := make([]zenRequestTool, len(tools))
	for index, tool := range tools {
		result[index] = zenRequestTool{
			Type: tool.Type,
			Function: zenRequestToolSpec{
				Name:        tool.Function.Name,
				Description: tool.Function.Description,
				Parameters:  tool.Function.Parameters,
				Strict:      false,
			},
		}
	}
	return result
}

// newZenSessionID returns an OpenCode-style ses_ identifier. The time field
// descends so newer sessions sort first, as in OpenCode's identifier format.
func newZenSessionID() (string, error) {
	timeField := nextZenIDTime()
	tail, err := newZenIDRandomTail()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("ses_%012x%s", zenIDTimeMask-timeField, tail), nil
}

func nextZenIDTime() uint64 {
	// OpenCode stores Unix milliseconds in the high 36 bits and a monotonically
	// increasing sequence counter in the low 12 bits.
	currentMillis := uint64(time.Now().UnixMilli())
	zenIDClock.Lock()
	defer zenIDClock.Unlock()
	if !zenIDClock.initialized || currentMillis > zenIDClock.lastMillis {
		zenIDClock.lastMillis = currentMillis
		zenIDClock.counter = 1
		zenIDClock.initialized = true
	} else {
		zenIDClock.counter++
		if zenIDClock.counter > zenIDCounterMask {
			zenIDClock.lastMillis++
			zenIDClock.counter = 0
		}
	}
	return ((zenIDClock.lastMillis << 12) + uint64(zenIDClock.counter)) & zenIDTimeMask
}

func newZenIDRandomTail() (string, error) {
	result := make([]byte, zenIDRandomChars)
	for index := range result {
		var randomByte [1]byte
		for {
			if _, err := io.ReadFull(cryptorand.Reader, randomByte[:]); err != nil {
				return "", err
			}
			// 248 is the largest multiple of 62 below 256, avoiding modulo bias.
			if randomByte[0] < 248 {
				result[index] = zenIDAlphabet[int(randomByte[0])%len(zenIDAlphabet)]
				break
			}
		}
	}
	return string(result), nil
}

func (p *OpenCodeZen) completeStream(ctx context.Context, endpoint string, body []byte, sessionID string) (contracts.Completion, error) {
	client := p.cfg.HTTP
	if client == nil {
		client = NewOpenCodeZenHTTPClient(nil)
	}
	wireBody, gzipped, err := encodeZenRequest(endpoint, body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(wireBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "*/*")
	if gzipped {
		req.Header.Set("Content-Encoding", "gzip")
	}
	if err := setZenIdentityHeaders(req.Header, sessionID, p.projectID); err != nil {
		return nil, fmt.Errorf("create OpenCode Zen trace headers: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+zenBearerToken(p.cfg.Token))
	if p.cfg.Debug {
		fmt.Fprintf(os.Stderr, "[capelin-go] >>> POST %s\n\n%s\n\n", endpoint, body)
	}

	resp, err := p.doProviderRequest(ctx, client, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &retryableTransportError{err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
		resp.Body.Close()
		if readErr != nil {
			return nil, &retryableTransportError{err: readErr}
		}
		return nil, modelHTTPError(resp.StatusCode, resp.Status, raw)
	}
	defer resp.Body.Close()

	completion, err := parseZenSSE(ctx, resp.Body)
	if err != nil {
		return nil, err
	}
	if p.cfg.Debug {
		fmt.Fprintf(os.Stderr, "[capelin-go] <<< RESPONSE %s (buffered Zen SSE)\n\ncontent=%q\nreasoning=%q\ntool_calls=%v\n\n", resp.Status, completion.Content(), completion.ReasoningContent(), completion.ToolCalls())
	}
	return completion, nil
}

func (p *OpenCodeZen) doProviderRequest(ctx context.Context, client *http.Client, request *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		current := request.Clone(ctx)
		if request.GetBody != nil {
			body, err := request.GetBody()
			if err != nil {
				return nil, err
			}
			current.Body = body
		}

		response, err := client.Do(current)
		if err != nil {
			return nil, err
		}
		if zenFreeUsageLimitResponse(response) {
			return response, nil
		}
		if attempt >= zenRetryCount || !zenResponseRetryable(response) || request.GetBody == nil {
			return response, nil
		}

		delay := zenRetryDelay(attempt+1, response.Header)
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		_ = response.Body.Close()
		sleep := p.retrySleep
		if sleep == nil {
			sleep = sleepZenWithContext
		}
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// zenFreeUsageLimitResponse identifies the anonymous free-model quota refusal.
// Zen may mark it retryable and attach a long Retry-After even though another
// identical request cannot restore the exhausted allowance. Preserve the
// response body so the caller can return the upstream error unchanged.
func zenFreeUsageLimitResponse(response *http.Response) bool {
	if response == nil || response.StatusCode != http.StatusTooManyRequests || response.Body == nil {
		return false
	}
	prefix, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	response.Body = io.NopCloser(io.MultiReader(bytes.NewReader(prefix), response.Body))
	if err != nil {
		return false
	}
	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(prefix, &payload); err != nil {
		return false
	}
	return strings.EqualFold(payload.Type, "FreeUsageLimitError") ||
		strings.EqualFold(payload.Error.Type, "FreeUsageLimitError") ||
		strings.EqualFold(payload.Error.Code, "FreeUsageLimitError")
}

func zenResponseRetryable(response *http.Response) bool {
	switch strings.ToLower(strings.TrimSpace(response.Header.Get("x-should-retry"))) {
	case "true":
		return true
	case "false":
		return false
	}
	switch response.StatusCode {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
		return true
	default:
		return false
	}
}

func zenRetryDelay(attempt int, headers http.Header) time.Duration {
	delay := 2 * time.Second
	for index := 1; index < attempt && delay < 10*time.Second; index++ {
		delay *= 2
	}
	if delay > 10*time.Second {
		delay = 10 * time.Second
	}
	delay = time.Duration(float64(delay) * (0.8 + rand.Float64()*0.4))
	if minimum := zenRetryAfter(headers); minimum > delay {
		delay = minimum
	}
	if delay > zenRetryMax {
		delay = zenRetryMax
	}
	return delay
}

func zenRetryAfter(headers http.Header) time.Duration {
	if value := strings.TrimSpace(headers.Get("retry-after-ms")); value != "" {
		return parseZenRetryAfter(value, time.Millisecond)
	}
	value := strings.TrimSpace(headers.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if delay := parseZenRetryAfter(value, time.Second); delay > 0 {
		return delay
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

func parseZenRetryAfter(value string, unit time.Duration) time.Duration {
	amount, err := strconv.ParseFloat(value, 64)
	if err != nil || amount <= 0 {
		return 0
	}
	if amount >= float64(zenRetryMax)/float64(unit) {
		return zenRetryMax
	}
	return time.Duration(amount * float64(unit))
}

func sleepZenWithContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// isAnonymousZenRequest reports whether a token is the anonymous public key,
// either implicitly (empty) or explicitly. Anonymous requests cannot use
// account-only tools.
func isAnonymousZenRequest(token string) bool {
	token = strings.TrimSpace(token)
	return token == "" || strings.EqualFold(token, openCodeZenAnonymous)
}

// setZenIdentityHeaders emits the OpenCode client identity and trace metadata.
// The session ID doubles as the affinity key for stateless requests.
func setZenIdentityHeaders(h http.Header, sessionID, projectID string) error {
	h.Set("User-Agent", openCodeZenUserAgent)
	h.Set("x-opencode-client", openCodeZenClient)
	h.Set("x-opencode-project", projectID)
	h.Set("x-opencode-session-id", sessionID)
	h.Set("x-opencode-session", sessionID)
	h.Set("x-session-affinity", sessionID)
	h.Set("X-Session-Id", sessionID)
	var trace [32]byte
	if _, err := io.ReadFull(cryptorand.Reader, trace[:]); err != nil {
		return err
	}
	traceID, spanID, parentSpanID := trace[:16], trace[16:24], trace[24:]
	traceIDHex, spanIDHex, parentSpanIDHex := fmt.Sprintf("%x", traceID), fmt.Sprintf("%x", spanID), fmt.Sprintf("%x", parentSpanID)
	h.Set("traceparent", "00-"+traceIDHex+"-"+spanIDHex+"-01")
	h.Set("b3", traceIDHex+"-"+spanIDHex+"-1-"+parentSpanIDHex)
	return nil
}

// zenBearerToken returns the credential for the Authorization header. An empty
// or "public" token uses Zen's anonymous key, as the gateway does.
func zenBearerToken(token string) string {
	if isAnonymousZenRequest(token) {
		return openCodeZenAnonymous
	}
	return strings.TrimSpace(token)
}

// encodeZenRequest gzips JSON bodies sent to HTTPS opencode.ai hosts, which is
// the request encoding OpenCode's provider uses for these hosts.
func encodeZenRequest(endpoint string, body []byte) ([]byte, bool, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "https" {
		return body, false, nil
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "opencode.ai" && !strings.HasSuffix(host, ".opencode.ai") {
		return body, false, nil
	}
	level := gzip.DefaultCompression
	if len(body) > zenGzipThreshold {
		level = gzip.BestSpeed
	}
	var out bytes.Buffer
	writer, err := gzip.NewWriterLevel(&out, level)
	if err != nil {
		return nil, false, fmt.Errorf("create gzip writer: %w", err)
	}
	if _, err := writer.Write(body); err != nil {
		_ = writer.Close()
		return nil, false, fmt.Errorf("compress Zen request: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, false, fmt.Errorf("finish compressed Zen request: %w", err)
	}
	return out.Bytes(), true, nil
}

func parseZenSSE(ctx context.Context, body io.Reader) (contracts.Completion, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)

	var content strings.Builder
	var reasoning strings.Builder
	var role string
	var toolCalls []zenToolCall
	var sawEvent bool
	var completed bool
	var dataLines []string
	contentSeen := false
	reasoningSeen := false

	processEvent := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		data := strings.Join(dataLines, "\n")
		dataLines = nil
		if strings.TrimSpace(data) == "[DONE]" {
			completed = true
			return nil
		}

		var chunk zenStreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return fmt.Errorf("invalid SSE event: %w", err)
		}
		sawEvent = true
		if len(chunk.Choices) == 0 {
			return nil
		}
		choice := chunk.Choices[0]
		if choice.Delta.Role != "" {
			role = choice.Delta.Role
		}
		if choice.Delta.Content != nil {
			content.WriteString(*choice.Delta.Content)
			contentSeen = true
		}
		if choice.Delta.ReasoningContent != nil {
			reasoning.WriteString(*choice.Delta.ReasoningContent)
			reasoningSeen = true
		} else if choice.Delta.Reasoning != nil {
			reasoning.WriteString(*choice.Delta.Reasoning)
			reasoningSeen = true
		}
		for _, delta := range choice.Delta.ToolCalls {
			if delta.Index < 0 {
				return fmt.Errorf("Zen SSE stream contained invalid negative tool-call index %d", delta.Index)
			}
			for len(toolCalls) <= delta.Index {
				toolCalls = append(toolCalls, zenToolCall{})
			}
			call := &toolCalls[delta.Index]
			if delta.ID != "" {
				call.ID = delta.ID
			}
			if delta.Type != "" {
				call.Type = delta.Type
			}
			if delta.Function.Name != "" {
				call.Name = delta.Function.Name
			}
			call.Arguments.WriteString(delta.Function.Arguments)
		}
		if choice.FinishReason != nil && strings.TrimSpace(*choice.FinishReason) != "" {
			completed = true
		}
		return nil
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := processEvent(); err != nil {
				return nil, err
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(value, " ") {
				value = value[1:]
			}
			dataLines = append(dataLines, value)
			continue
		}
		if strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
			continue
		}
		return nil, fmt.Errorf("invalid SSE line: %q", line)
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read Zen SSE stream: %w", err)
	}
	if err := processEvent(); err != nil {
		return nil, err
	}
	if !sawEvent {
		return nil, errors.New("Zen SSE stream contained no events")
	}
	if !completed {
		return nil, errors.New("Zen SSE stream ended before completion")
	}

	message := CompletionMessage{Role: role}
	if message.Role == "" {
		message.Role = "assistant"
	}
	if contentSeen {
		value := content.String()
		message.Content = &value
	}
	if reasoningSeen {
		value := reasoning.String()
		message.ReasoningContent = &value
	}
	for _, call := range toolCalls {
		if call.ID == "" || call.Name == "" {
			return nil, errors.New("Zen SSE stream contained an incomplete tool call")
		}
		arguments := strings.TrimSpace(call.Arguments.String())
		if arguments == "" {
			arguments = "{}"
		}
		if !json.Valid([]byte(arguments)) {
			return nil, errors.New("Zen SSE stream contained malformed tool-call arguments")
		}
		typeName := call.Type
		if typeName == "" {
			typeName = "function"
		}
		message.ToolCalls = append(message.ToolCalls, contracts.ToolCall{
			ID: call.ID, Type: typeName,
			Function: contracts.FunctionCall{Name: call.Name, Arguments: arguments},
		})
	}
	return completionMessage{message: message}, nil
}

type zenToolCall struct {
	ID        string
	Type      string
	Name      string
	Arguments strings.Builder
}

func zenReasoningEffort(reasoning string) string {
	if strings.EqualFold(strings.TrimSpace(reasoning), "max") {
		return "high"
	}
	return reasoning
}

var _ contracts.Provider = (*OpenCodeZen)(nil)
