package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"capelin-go/internal/contracts"
)

func TestOpenCodeZenPreservesEditFileToolSchemaLikeGateway(t *testing.T) {
	parameters := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":         map[string]any{"type": "string"},
			"old_str":      map[string]any{"type": "string"},
			"new_str":      map[string]any{"type": "string"},
			"content_hash": map[string]any{"type": "string"},
		},
		"required":             []any{"path", "old_str", "new_str", "content_hash"},
		"additionalProperties": false,
	}

	tool := contracts.Tool{
		Type: "function",
		Function: contracts.ToolSpec{
			Name:        "edit_file",
			Description: "Replace an exact string using a compact or legacy full-file content hash.",
			Parameters:  parameters,
		},
	}
	var request zenRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(zenRequestBody(t, r)).Decode(&request); err != nil {
			t.Errorf("decode Zen request: %v", err)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	provider := NewOpenCodeZen(Config{Endpoint: "https://opencode.ai/zen/v1/chat/completions", Token: "paid-token", HTTP: zenTestClient(server.URL)})
	if _, err := provider.Complete(context.Background(), provider.Initialize(nil, "edit"), []contracts.Tool{tool}, "model", ""); err != nil {
		t.Fatalf("Zen completion: %v", err)
	}
	if len(request.Tools) != 1 {
		t.Fatalf("wire tool count = %d, want one", len(request.Tools))
	}
	wireTool := request.Tools[0]
	if wireTool.Type != tool.Type || wireTool.Function.Name != tool.Function.Name ||
		wireTool.Function.Description != tool.Function.Description ||
		!reflect.DeepEqual(wireTool.Function.Parameters, tool.Function.Parameters) || wireTool.Function.Strict {
		t.Fatalf("wire edit_file tool = %#v, want caller schema with OpenCode strict=false", wireTool)
	}
}
