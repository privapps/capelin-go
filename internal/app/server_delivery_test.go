package app

import (
	"bytes"
	"capelin-go/internal/server"
	"capelin-go/internal/types"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerDeliveryUsesApplicationExecutorForBothModes(t *testing.T) {
	a := &app{
		cfg:       config{model: "default-model", reasoning: "default-reasoning"},
		dataStore: newDataStore(),
	}
	var mu sync.Mutex
	var requests []*server.ExecutionRequest
	executor := server.ExecutorFunc(func(_ context.Context, request *server.ExecutionRequest) (server.ExecutionResult, error) {
		mu.Lock()
		copyRequest := *request
		copyRequest.Messages = append([]types.Message(nil), request.Messages...)
		requests = append(requests, &copyRequest)
		mu.Unlock()
		return server.ExecutionResult{Content: "from executor"}, nil
	})
	handler := newServerHandlerWithExecutor(a, map[string]bool{toolWebSearch: true}, executor)
	body := `{"model":"","reasoning":{"effort":""},"messages":[{"role":"user","content":"hello"}]}`
	endpoint := url.QueryEscape("https://remote.example/v1/chat/completions")

	syncRequest := httptest.NewRequest(http.MethodPost, "/?endpoint="+endpoint, strings.NewReader(body))
	syncRequest.Header.Set("Authorization", "Bearer token")
	syncResponse := httptest.NewRecorder()
	handler.ServeHTTP(syncResponse, syncRequest)
	if syncResponse.Code != http.StatusOK || !strings.Contains(syncResponse.Body.String(), "from executor") {
		t.Fatalf("sync response = %d: %s", syncResponse.Code, syncResponse.Body.String())
	}

	asyncRequest := httptest.NewRequest(http.MethodPost, "/async/?endpoint="+endpoint, strings.NewReader(body))
	asyncRequest.Header.Set("Authorization", "Bearer token")
	asyncResponse := httptest.NewRecorder()
	handler.ServeHTTP(asyncResponse, asyncRequest)
	if asyncResponse.Code != http.StatusAccepted {
		t.Fatalf("async response = %d: %s", asyncResponse.Code, asyncResponse.Body.String())
	}
	var accepted map[string]string
	if err := json.Unmarshal(asyncResponse.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	found := false
	for time.Now().Before(deadline) {
		poll := httptest.NewRecorder()
		handler.ServeHTTP(poll, httptest.NewRequest(http.MethodGet, "/data?key="+url.QueryEscape(accepted["id"]), nil))
		if poll.Code == http.StatusOK {
			if !strings.Contains(poll.Body.String(), "from executor") {
				t.Fatalf("unexpected async result: %s", poll.Body.String())
			}
			found = true
			break
		}
		if poll.Code != http.StatusNotFound {
			t.Fatalf("poll status = %d: %s", poll.Code, poll.Body.String())
		}
		time.Sleep(time.Millisecond)
	}
	if !found {
		t.Fatal("timed out polling executor result")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("executor calls = %d, want 2", len(requests))
	}
	for _, request := range requests {
		if request.RemoteBase != "https://remote.example/v1/chat/completions" || request.Model != "default-model" || request.Reasoning != "default-reasoning" {
			t.Fatalf("request normalization = %#v", request)
		}
		if len(request.Messages) != 1 || request.Messages[0].Role != "system" || request.Question != "hello" {
			t.Fatalf("normalized messages/question = %#v/%q", request.Messages, request.Question)
		}
	}
}

func TestServerDeliveryRecoversSynchronousExecutorPanic(t *testing.T) {
	a := &app{cfg: config{}, dataStore: newDataStore()}
	handler := newServerHandlerWithExecutor(a, nil, server.ExecutorFunc(func(context.Context, *server.ExecutionRequest) (server.ExecutionResult, error) {
		panic("delivery panic")
	}))
	req := httptest.NewRequest(http.MethodPost, "/?endpoint=https%3A%2F%2Fremote.example", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Authorization", "Bearer token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "delivery panic") {
		t.Fatalf("panic response = %d: %s", response.Code, response.Body.String())
	}
}

func TestServerDeliveryNeverTriggersConfiguredLocalIdleHook(t *testing.T) {
	var hookCalls atomic.Int32
	hook := newIdleHookRunner("local-hook", []string{"must-not-run"}, t.TempDir(), true,
		func(context.Context, string, string, bool, []string) (string, error) {
			hookCalls.Add(1)
			return `{"exit_code":0}`, nil
		}, &bytes.Buffer{})
	if hook == nil {
		t.Fatal("configured local hook did not create a runner")
	}
	defer hook.drainAndClose()

	a := &app{
		cfg:       config{model: "server-model", reasoning: "server-reasoning", yolo: true, idleHookCommand: "local-hook", idleHookArgs: []string{"must-not-run"}},
		dataStore: newDataStore(),
		idleHooks: hook,
	}
	serverApp, _ := a.newServerExecutionApp(&server.ExecutionRequest{
		RemoteBase: "https://remote.example/v1/chat/completions", Model: "server-model",
		AllowedTools: map[string]bool{toolWebSearch: true},
	})
	if serverApp.idleHooks != nil || serverApp.cfg.idleHookCommand != "" || len(serverApp.cfg.idleHookArgs) != 0 {
		t.Fatal("server execution inherited a local idle hook")
	}

	var executionCalls atomic.Int32
	var exposedProgram atomic.Bool
	executor := server.ExecutorFunc(func(_ context.Context, request *server.ExecutionRequest) (server.ExecutionResult, error) {
		if request.AllowedTools[toolExecuteProgram] {
			exposedProgram.Store(true)
		}
		switch request.Question {
		case "hello":
			if executionCalls.Add(1) == 1 {
				return server.ExecutionResult{Content: "sync answer"}, nil
			}
			return server.ExecutionResult{}, errors.New("sync failure")
		case "async-success":
			return server.ExecutionResult{Content: "async answer"}, nil
		case "async-timeout":
			return server.ExecutionResult{}, context.DeadlineExceeded
		default:
			return server.ExecutionResult{}, context.Canceled
		}
	})
	handler := newServerHandlerWithExecutor(a, map[string]bool{toolWebSearch: true}, executor)
	endpoint := url.QueryEscape("https://remote.example/v1/chat/completions")
	post := func(path, question string) *httptest.ResponseRecorder {
		body := `{"messages":[{"role":"user","content":"` + question + `"}]}`
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}

	syncSuccess := post("/?endpoint="+endpoint, "hello")
	if syncSuccess.Code != http.StatusOK || !strings.Contains(syncSuccess.Body.String(), "sync answer") {
		t.Fatalf("sync success response = %d: %s", syncSuccess.Code, syncSuccess.Body.String())
	}
	syncFailure := post("/?endpoint="+endpoint, "hello")
	if syncFailure.Code != http.StatusInternalServerError || !strings.Contains(syncFailure.Body.String(), "sync failure") {
		t.Fatalf("sync failure response = %d: %s", syncFailure.Code, syncFailure.Body.String())
	}

	asyncRequests := make([]struct {
		question string
		id       string
	}, 0, 3)
	for _, question := range []string{"async-success", "async-timeout", "async-cancel"} {
		response := post("/async/?endpoint="+endpoint, question)
		if response.Code != http.StatusAccepted {
			t.Fatalf("async response = %d: %s", response.Code, response.Body.String())
		}
		var accepted map[string]string
		if err := json.Unmarshal(response.Body.Bytes(), &accepted); err != nil {
			t.Fatal(err)
		}
		asyncRequests = append(asyncRequests, struct {
			question string
			id       string
		}{question: question, id: accepted["id"]})
	}
	for _, asyncRequest := range asyncRequests {
		deadline := time.Now().Add(2 * time.Second)
		for {
			poll := httptest.NewRecorder()
			handler.ServeHTTP(poll, httptest.NewRequest(http.MethodGet, "/data?key="+url.QueryEscape(asyncRequest.id), nil))
			if poll.Code == http.StatusOK {
				if asyncRequest.question == "async-success" && !strings.Contains(poll.Body.String(), "async answer") {
					t.Fatalf("unexpected async success result: %s", poll.Body.String())
				}
				if asyncRequest.question != "async-success" && !strings.Contains(poll.Body.String(), "async_error") {
					t.Fatalf("unexpected async terminal result: %s", poll.Body.String())
				}
				break
			}
			if poll.Code != http.StatusNotFound {
				t.Fatalf("async poll status = %d: %s", poll.Code, poll.Body.String())
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out polling async result %q", asyncRequest.id)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if got := hookCalls.Load(); got != 0 {
		t.Fatalf("server requests triggered local idle hook %d time(s)", got)
	}
	if exposedProgram.Load() {
		t.Fatal("server request exposed execute_program")
	}
}

func TestServerAsyncAdmissionContractRemainsUnchangedWithIdleHook(t *testing.T) {
	var hookCalls atomic.Int32
	hook := newIdleHookRunner("local-hook", nil, t.TempDir(), true,
		func(context.Context, string, string, bool, []string) (string, error) {
			hookCalls.Add(1)
			return `{"exit_code":0}`, nil
		}, &bytes.Buffer{})
	defer hook.drainAndClose()

	a := &app{cfg: config{model: "server-model", idleHookCommand: "local-hook", yolo: true}, dataStore: newDataStore(), idleHooks: hook}
	var executorCalls atomic.Int32
	handler := newServerHandlerWithExecutor(a, map[string]bool{toolWebSearch: true}, server.ExecutorFunc(func(context.Context, *server.ExecutionRequest) (server.ExecutionResult, error) {
		executorCalls.Add(1)
		return server.ExecutionResult{Content: "must not run"}, nil
	}))
	oldSemaphore := asyncSem
	limitedSemaphore := make(chan struct{}, 1)
	asyncSem = limitedSemaphore
	server.SetAsyncSemaphore(limitedSemaphore)
	defer func() {
		asyncSem = oldSemaphore
		server.SetAsyncSemaphore(oldSemaphore)
	}()
	limitedSemaphore <- struct{}{}

	req := httptest.NewRequest(http.MethodPost, "/async/?endpoint=https%3A%2F%2Fremote.example%2Fv1", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Authorization", "Bearer token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "1" || !strings.Contains(response.Body.String(), "async capacity exhausted") {
		t.Fatalf("admission response = %d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	if executorCalls.Load() != 0 || hookCalls.Load() != 0 {
		t.Fatalf("rejected async request executed work: executor=%d hook=%d", executorCalls.Load(), hookCalls.Load())
	}
	<-limitedSemaphore
}

func TestServerCompositionClonesConfiguredToolPolicy(t *testing.T) {
	a := &app{cfg: config{}, dataStore: newDataStore()}
	allowed := map[string]bool{toolWebSearch: true}
	var seen []bool
	handler := newServerHandlerWithExecutor(a, allowed, server.ExecutorFunc(func(_ context.Context, request *server.ExecutionRequest) (server.ExecutionResult, error) {
		seen = append(seen, request.AllowedTools[toolExecuteProgram])
		request.AllowedTools[toolExecuteProgram] = true
		return server.ExecutionResult{Content: "ok"}, nil
	}))
	allowed[toolExecuteProgram] = true
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/?endpoint=https://remote.example/v1", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
		req.Header.Set("Authorization", "Bearer token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("response = %d: %s", response.Code, response.Body.String())
		}
	}
	if len(seen) != 2 || seen[0] || seen[1] {
		t.Fatalf("executor received a tool outside the configured server policy: %#v", seen)
	}
}

func TestServerExecutionUsesOpenCodeZenHTTPTransport(t *testing.T) {
	baseClient := &http.Client{Transport: &http.Transport{ForceAttemptHTTP2: true}}
	a := &app{
		cfg:    config{workspaceRoot: t.TempDir()},
		client: &client{http: baseClient},
	}
	execution := &server.ExecutionRequest{
		RemoteBase: "https://opencode.ai/inference/openai/v1/chat/completions",
		Model:      "mimo-v2.6-flash-free",
	}
	serverApp, _ := a.newServerExecutionApp(execution)

	if serverApp.client.workspaceRoot != a.cfg.workspaceRoot {
		t.Fatalf("server workspace root = %q, want %q", serverApp.client.workspaceRoot, a.cfg.workspaceRoot)
	}
	transport, ok := serverApp.client.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("server OpenCode Zen transport = %T, want *http.Transport", serverApp.client.http.Transport)
	}
	if transport == baseClient.Transport || transport.ForceAttemptHTTP2 || transport.DialTLSContext == nil {
		t.Fatalf("server OpenCode Zen transport was not gateway-compatible: %#v", transport)
	}
}

func TestServerExecutionUsesOpenCodeZenTransportInsideSecureClient(t *testing.T) {
	baseClient := (serverSecurityPolicy{}).secureHTTPClient()
	baseSecureTransport, ok := baseClient.Transport.(*SecureTransport)
	if !ok {
		t.Fatalf("server base transport = %T, want *SecureTransport", baseClient.Transport)
	}
	a := &app{
		cfg:    config{workspaceRoot: t.TempDir()},
		client: &client{http: baseClient},
	}
	execution := &server.ExecutionRequest{
		RemoteBase:  "https://opencode.ai/inference/openai/v1/chat/completions",
		RemoteToken: "public",
		Model:       "mimo-v2.6-flash-free",
	}
	serverApp, runtime := a.newServerExecutionApp(execution)

	secureTransport, ok := serverApp.client.http.Transport.(*SecureTransport)
	if !ok {
		t.Fatalf("server OpenCode Zen transport = %T, want *SecureTransport to retain server protections", serverApp.client.http.Transport)
	}
	if secureTransport.Policy != baseSecureTransport.Policy || secureTransport.Authorize == nil {
		t.Fatal("OpenCode Zen transport lost secure target authorization or dial policy")
	}
	if serverApp.isToolEnabled(runtime, toolReadFile) || len(serverApp.client.openCodeZenCompatibilityTools) != 1 || serverApp.client.openCodeZenCompatibilityTools[0] != toolReadFile {
		t.Fatal("OpenCode Zen compatibility read schema was not separated from server runtime permissions")
	}
	transport, ok := secureTransport.Base.(*http.Transport)
	if !ok {
		t.Fatalf("OpenCode Zen secure base transport = %T, want *http.Transport", secureTransport.Base)
	}
	if transport.ForceAttemptHTTP2 || transport.DialTLSContext == nil || transport.TLSClientConfig == nil || len(transport.TLSClientConfig.NextProtos) != 1 || transport.TLSClientConfig.NextProtos[0] != "http/1.1" {
		t.Fatalf("server OpenCode Zen transport was not gateway-compatible: %#v", transport)
	}
}

func TestOpenCodeZenWebRequestReturnsProviderCompletion(t *testing.T) {
	var upstreamCalls int
	var completionToolNames []string
	transport := serverRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		upstreamCalls++
		if got := request.Header.Get("Authorization"); got != "Bearer public" {
			return nil, errors.New("OpenCode Zen request did not use the public token")
		}
		var body string
		switch {
		case request.Method == http.MethodGet && request.URL.Path == "/zen/v1/models":
			body = `{"data":[{"id":"mimo-v2.6-flash-free","name":"Mimo Flash Free","type":"chat","recommended_api":"chat-completions","limit":{"output":64000},"cost":{"text":{"input":{"price":0},"output":{"price":0}}},"api":{"chat-completions":{"base_url":"https://opencode.ai/inference/openai/v1"}}}]}`
		case request.Method == http.MethodPost && request.URL.Path == "/inference/openai/v1/chat/completions":
			requestBody := io.Reader(request.Body)
			if request.Header.Get("Content-Encoding") == "gzip" {
				compressed, err := gzip.NewReader(request.Body)
				if err != nil {
					return nil, err
				}
				defer compressed.Close()
				requestBody = compressed
			}
			var payload struct {
				Tools []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			if err := json.NewDecoder(requestBody).Decode(&payload); err != nil {
				return nil, err
			}
			for _, tool := range payload.Tools {
				completionToolNames = append(completionToolNames, tool.Function.Name)
			}
			body = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"capelin-opencode-web-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
			return serverRoundTripResponse(request, http.StatusOK, "text/event-stream", body), nil
		default:
			return nil, errors.New("unexpected OpenCode Zen request: " + request.Method + " " + request.URL.Path)
		}
		return serverRoundTripResponse(request, http.StatusOK, "application/json", body), nil
	})
	a := &app{
		cfg:       config{model: "mimo-v2.6-flash-free", workspaceRoot: t.TempDir()},
		client:    &client{http: &http.Client{Transport: transport}, openCodeZenCompatibilityTools: []string{toolReadFile}},
		dataStore: newDataStore(),
	}
	handler := newServerHandler(a, map[string]bool{toolWebSearch: true, toolFetchPage: true})
	request := httptest.NewRequest(http.MethodPost,
		"/?endpoint="+url.QueryEscape("https://opencode.ai/inference/openai/v1/chat/completions"),
		strings.NewReader(`{"messages":[{"role":"user","content":"Reply with exactly this text and nothing else: capelin-opencode-web-ok"}]}`),
	)
	request.Header.Set("Authorization", "Bearer public")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("OpenCode Zen web response = %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode OpenCode Zen web response: %v", err)
	}
	if len(payload.Choices) != 1 || payload.Choices[0].Message.Content != "capelin-opencode-web-ok" {
		t.Fatalf("OpenCode Zen web content = %#v, want exact smoke response", payload.Choices)
	}
	if upstreamCalls != 2 {
		t.Fatalf("OpenCode Zen upstream calls = %d, want model catalog and completion", upstreamCalls)
	}
	if !reflect.DeepEqual(completionToolNames, []string{"read", "websearch", "webfetch"}) {
		t.Fatalf("OpenCode Zen web tools = %v, want compatibility schema plus enabled web tools", completionToolNames)
	}
}

func TestOpenCodeZenServerHTTPClientUsesSecureTLS(t *testing.T) {
	var upstreamProto string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		upstreamProto = request.Proto
		_, _ = io.WriteString(w, "secure gateway ok")
	}))
	defer upstream.Close()

	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	policy := &secureDialPolicy{
		AllowPrivate: func(string) bool { return true },
	}
	secureClient := &http.Client{Timeout: requestTimeout, Transport: &SecureTransport{
		Base:   &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"}},
		Policy: policy,
		Authorize: func(target *url.URL) error {
			if target.Hostname() != "127.0.0.1" {
				return errors.New("unexpected upstream hostname")
			}
			return nil
		},
	}}

	zenClient := openCodeZenServerHTTPClient(secureClient)
	response, err := zenClient.Get(upstream.URL)
	if err != nil {
		t.Fatalf("OpenCode Zen secure HTTPS request: %v", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read secure HTTPS response: %v", err)
	}
	if string(data) != "secure gateway ok" || upstreamProto != "HTTP/1.1" {
		t.Fatalf("secure HTTPS result = %q over %s, want expected body over HTTP/1.1", data, upstreamProto)
	}
}

type serverRoundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip serverRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func serverRoundTripResponse(request *http.Request, status int, contentType, body string) *http.Response {
	header := make(http.Header)
	header.Set("Content-Type", contentType)
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    request,
	}
}
