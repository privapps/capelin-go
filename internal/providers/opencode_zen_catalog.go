package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const zenCatalogTTL = 10 * time.Minute

type zenCatalogEnvelope struct {
	Data []zenCatalogModel `json:"data"`
}

type zenCatalogModel struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	RecommendedAPI string `json:"recommended_api"`
	Limit          struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
	Cost struct {
		Text struct {
			Input  *zenPrice `json:"input"`
			Output *zenPrice `json:"output"`
		} `json:"text"`
	} `json:"cost"`
	Capabilities struct {
		Cache json.RawMessage `json:"cache"`
	} `json:"capabilities"`
	API map[string]zenCatalogRoute `json:"api"`
}

type zenPrice struct {
	Price *float64 `json:"price"`
}

type zenCatalogRoute struct {
	BaseURL       string `json:"base_url"`
	Compatibility struct {
		MaxTokensField      string `json:"max_tokens_field"`
		MaxTokensFieldCamel string `json:"maxTokensField"`
	} `json:"compatibility"`
	Capabilities struct {
		StreamUsage      *bool `json:"stream_usage"`
		StreamUsageCamel *bool `json:"streamUsage"`
	} `json:"capabilities"`
}

type zenResolvedRoute struct {
	Endpoint        string
	ModelName       string
	ContextTokens   int
	MaxOutputTokens int
	MaxTokensField  string
	StreamUsage     bool
	CacheAffinity   bool
}

func (p *OpenCodeZen) resolveZenRoute(ctx context.Context, modelID string) (zenResolvedRoute, error) {
	if !zenUsesModelCatalog(p.cfg.Endpoint) {
		return zenResolvedRoute{
			Endpoint:        p.cfg.Endpoint,
			MaxOutputTokens: zenDefaultMaxOutputTokens,
			MaxTokensField:  "max_completion_tokens",
			StreamUsage:     true,
		}, nil
	}

	models, err := p.loadZenCatalog(ctx)
	if err != nil {
		return zenResolvedRoute{}, err
	}
	var model zenCatalogModel
	found := false
	for _, candidate := range models {
		if candidate.ID == modelID {
			model, found = candidate, true
			break
		}
	}
	if !found || model.Type != "chat" || !model.isFree() {
		return zenResolvedRoute{}, fmt.Errorf("OpenCode Zen model %q is not available as a free chat model", modelID)
	}
	if model.RecommendedAPI != "" && model.RecommendedAPI != "chat-completions" {
		return zenResolvedRoute{}, fmt.Errorf("OpenCode Zen model %q uses the %s API", modelID, model.RecommendedAPI)
	}
	api, ok := model.API["chat-completions"]
	if !ok || strings.TrimSpace(api.BaseURL) == "" {
		return zenResolvedRoute{}, fmt.Errorf("OpenCode Zen model %q has no Chat Completions route", modelID)
	}
	outputTokens := model.Limit.Output
	if outputTokens <= 0 {
		outputTokens = zenDefaultMaxOutputTokens
	}
	streamUsage := true
	if api.Capabilities.StreamUsage != nil {
		streamUsage = *api.Capabilities.StreamUsage
	} else if api.Capabilities.StreamUsageCamel != nil {
		streamUsage = *api.Capabilities.StreamUsageCamel
	}
	return zenResolvedRoute{
		Endpoint:        strings.TrimRight(api.BaseURL, "/") + "/chat/completions",
		ModelName:       model.Name,
		ContextTokens:   model.Limit.Context,
		MaxOutputTokens: outputTokens,
		MaxTokensField:  zenCatalogMaxTokensField(api),
		StreamUsage:     streamUsage,
		CacheAffinity:   zenCatalogCacheAffinity(model.Capabilities.Cache),
	}, nil
}

// zenOpenCodeMaxOutputTokens follows OpenCode's outputLimit behavior: cap the
// model limit at 256,000, reserve 1% of the context window, and leave room for
// the estimated input plus 15% estimation headroom.
func zenOpenCodeMaxOutputTokens(contextTokens, modelOutputTokens, estimatedInputTokens int) int {
	if modelOutputTokens <= 0 {
		modelOutputTokens = zenDefaultMaxOutputTokens
	}
	if modelOutputTokens > 256_000 {
		modelOutputTokens = 256_000
	}
	if contextTokens <= 0 {
		return modelOutputTokens
	}
	contextHeadroom := contextTokens / 100
	if contextTokens%100 != 0 {
		contextHeadroom++
	}
	contextBudget := contextTokens - contextHeadroom
	inputBudget := (estimatedInputTokens*115 + 99) / 100
	remaining := contextBudget - inputBudget
	if remaining < 1_024 {
		remaining = 1_024
	}
	if remaining < modelOutputTokens {
		return remaining
	}
	return modelOutputTokens
}

func zenPromptTokenEstimate(messages []chatMessage, tools []zenRequestTool) int {
	prompt, err := json.Marshal(struct {
		Messages []chatMessage    `json:"messages"`
		Tools    []zenRequestTool `json:"tools,omitempty"`
	}{Messages: messages, Tools: tools})
	if err != nil {
		return 0
	}
	return (len(prompt) + 3) / 4
}

func zenUsesModelCatalog(endpoint string) bool {
	if IsOpenCodeZenEndpoint(endpoint) {
		return true
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	path := strings.TrimRight(parsed.Path, "/")
	return path == "/inference/openai/v1/chat/completions"
}

func (p *OpenCodeZen) loadZenCatalog(ctx context.Context) ([]zenCatalogModel, error) {
	p.catalogMu.Lock()
	defer p.catalogMu.Unlock()
	if len(p.catalogModels) > 0 && time.Since(p.catalogFetchedAt) < zenCatalogTTL {
		return p.catalogModels, nil
	}

	catalogURL, err := zenCatalogURL(p.cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, catalogURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build OpenCode Zen catalog request: %w", err)
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("User-Agent", openCodeZenUserAgent)
	req.Header.Set("Authorization", "Bearer "+zenBearerToken(p.cfg.Token))
	client := p.cfg.HTTP
	if client == nil {
		client = NewOpenCodeZenHTTPClient(nil)
	}
	response, requestErr := client.Do(req)
	p.catalogFetchedAt = time.Now()
	if requestErr != nil {
		if len(p.catalogModels) > 0 {
			return p.catalogModels, nil
		}
		return nil, fmt.Errorf("fetch OpenCode Zen model catalog: %w", requestErr)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(response.Body, 256))
		if len(p.catalogModels) > 0 {
			return p.catalogModels, nil
		}
		return nil, fmt.Errorf("fetch OpenCode Zen model catalog: HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(snippet)))
	}
	var catalog zenCatalogEnvelope
	if err := json.NewDecoder(io.LimitReader(response.Body, 32<<20)).Decode(&catalog); err != nil {
		if len(p.catalogModels) > 0 {
			return p.catalogModels, nil
		}
		return nil, fmt.Errorf("decode OpenCode Zen model catalog: %w", err)
	}
	p.catalogModels = catalog.Data
	return p.catalogModels, nil
}

func zenCatalogURL(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid OpenCode Zen endpoint %q", endpoint)
	}
	parsed.Path = "/zen/v1/models"
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	return parsed.String(), nil
}

func (model zenCatalogModel) isFree() bool {
	input, output := model.Cost.Text.Input, model.Cost.Text.Output
	return input != nil && output != nil && input.Price != nil && output.Price != nil && *input.Price == 0 && *output.Price == 0
}

func zenCatalogMaxTokensField(api zenCatalogRoute) string {
	field := api.Compatibility.MaxTokensField
	if field == "" {
		field = api.Compatibility.MaxTokensFieldCamel
	}
	if field == "max_tokens" || field == "max_completion_tokens" {
		return field
	}
	baseURL := strings.ToLower(api.BaseURL)
	if strings.Contains(baseURL, "deepseek.com") || strings.Contains(baseURL, "api.moonshot.ai") ||
		strings.Contains(baseURL, "api.together.") || strings.Contains(baseURL, "api.z.ai") ||
		strings.Contains(baseURL, "open.bigmodel.cn") || strings.Contains(baseURL, "integrate.api.nvidia.com") ||
		strings.Contains(baseURL, "cerebras.ai") || strings.Contains(baseURL, "llm.chutes.ai") ||
		strings.Contains(baseURL, "gateway.ai.cloudflare.com") || strings.Contains(baseURL, "api.cloudflare.com") {
		return "max_tokens"
	}
	return "max_completion_tokens"
}

func zenCatalogCacheAffinity(raw json.RawMessage) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("false")) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false
	}
	var cache map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cache); err != nil {
		return false
	}
	var affinity bool
	if err := json.Unmarshal(cache["affinity"], &affinity); err != nil {
		return false
	}
	return affinity
}
