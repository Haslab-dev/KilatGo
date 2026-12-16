package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/mcp"
)

func postRPC(t *testing.T, url string, payload map[string]any) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, nil
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode rpc response failed: %v", err)
	}
	return resp.StatusCode, out
}

func TestMCPServer_FullLifecycle(t *testing.T) {
	srv := mcp.NewServer("kilat-mcp", "0.4.0")
	srv.Tool("add", "Add two integers", map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]any{"type": "number"},
			"b": map[string]any{"type": "number"},
		},
	}, func(ctx context.Context, args map[string]any) (any, error) {
		a, _ := args["a"].(float64)
		b, _ := args["b"].(float64)
		return fmt.Sprintf("%g", a+b), nil
	})
	srv.Tool("fail", "Always fails", nil, func(ctx context.Context, args map[string]any) (any, error) {
		return nil, errors.New("boom")
	})
	srv.Resource("kilat://status", "System Status", "application/json", func(ctx context.Context, uri string) ([]byte, string, error) {
		return []byte(`{"ok":true}`), "", nil
	})
	srv.Prompt("summarize", "Summarize input", func(ctx context.Context, args map[string]any) (string, error) {
		topic, _ := args["topic"].(string)
		return "Summarize: " + topic, nil
	})

	app := kilatgo.New()
	srv.Mount(app, "/mcp")

	ts := httptest.NewServer(app)
	defer ts.Close()
	endpoint := ts.URL + "/mcp"

	// 1. initialize
	code, res := postRPC(t, endpoint, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": mcp.ProtocolVersion},
	})
	if code != 200 {
		t.Fatalf("initialize status = %d", code)
	}
	result := res["result"].(map[string]any)
	info := result["serverInfo"].(map[string]any)
	if info["name"] != "kilat-mcp" || info["version"] != "0.4.0" {
		t.Fatalf("unexpected serverInfo: %v", info)
	}

	// 2. notifications/initialized -> 204
	code, _ = postRPC(t, endpoint, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	if code != 204 {
		t.Fatalf("expected 204 for notification, got %d", code)
	}

	// 3. ping
	_, res = postRPC(t, endpoint, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	if res["error"] != nil {
		t.Fatalf("ping error: %v", res["error"])
	}

	// 4. tools/list
	_, res = postRPC(t, endpoint, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	tools := res["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}

	// 5. tools/call (success)
	_, res = postRPC(t, endpoint, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "add",
			"arguments": map[string]any{"a": 17, "b": 25},
		},
	})
	callRes := res["result"].(map[string]any)
	if callRes["isError"] != false {
		t.Fatalf("expected isError=false, got %v", callRes["isError"])
	}
	content := callRes["content"].([]any)[0].(map[string]any)
	if content["text"] != "42" {
		t.Fatalf("expected tool text \"42\", got %v", content["text"])
	}

	// 6. tools/call (tool execution error -> isError: true)
	_, res = postRPC(t, endpoint, map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params":  map[string]any{"name": "fail"},
	})
	if res["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected isError=true for failing tool")
	}

	// 7. resources/list & resources/read
	_, res = postRPC(t, endpoint, map[string]any{"jsonrpc": "2.0", "id": 6, "method": "resources/list"})
	resources := res["result"].(map[string]any)["resources"].([]any)
	if len(resources) != 1 {
		t.Fatalf("expected 1 resource, got %d", len(resources))
	}

	_, res = postRPC(t, endpoint, map[string]any{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "resources/read",
		"params":  map[string]any{"uri": "kilat://status"},
	})
	contents := res["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)
	if contents["text"] != `{"ok":true}` || contents["mimeType"] != "application/json" {
		t.Fatalf("unexpected resource content: %v", contents)
	}

	// 8. prompts/list & prompts/get
	_, res = postRPC(t, endpoint, map[string]any{"jsonrpc": "2.0", "id": 8, "method": "prompts/list"})
	prompts := res["result"].(map[string]any)["prompts"].([]any)
	if len(prompts) != 1 {
		t.Fatalf("expected 1 prompt, got %d", len(prompts))
	}

	_, res = postRPC(t, endpoint, map[string]any{
		"jsonrpc": "2.0",
		"id":      9,
		"method":  "prompts/get",
		"params": map[string]any{
			"name":      "summarize",
			"arguments": map[string]any{"topic": "KilatGo"},
		},
	})
	msgs := res["result"].(map[string]any)["messages"].([]any)
	msgText := msgs[0].(map[string]any)["content"].(map[string]any)["text"]
	if msgText != "Summarize: KilatGo" {
		t.Fatalf("unexpected prompt text: %v", msgText)
	}

	// 9. GET /mcp SSE endpoint
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET SSE failed: %v", err)
	}
	defer sseResp.Body.Close()
	if !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", sseResp.Header.Get("Content-Type"))
	}
	br := bufio.NewReader(sseResp.Body)
	line1, _ := br.ReadString('\n')
	line2, _ := br.ReadString('\n')
	if !strings.Contains(line1, "event: endpoint") || !strings.Contains(line2, "data: /mcp") {
		t.Fatalf("unexpected SSE handshake: %q %q", line1, line2)
	}
}
