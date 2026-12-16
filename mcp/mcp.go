package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"unicode/utf8"

	kilat "github.com/Haslab-dev/KilatGo"
)

const ProtocolVersion = "2024-11-05"

// ToolHandler executes an MCP tool call with the provided JSON arguments.
type ToolHandler func(ctx context.Context, args map[string]any) (any, error)

// ResourceHandler reads an MCP resource by URI and returns its bytes and MIME type.
type ResourceHandler func(ctx context.Context, uri string) ([]byte, string, error)

// PromptHandler renders an MCP prompt with optional arguments.
type PromptHandler func(ctx context.Context, args map[string]any) (string, error)

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	fn          ToolHandler
}

type resourceDef struct {
	URI      string `json:"uri"`
	Name     string `json:"name"`
	MimeType string `json:"mimeType,omitempty"`
	fn       ResourceHandler
}

type promptDef struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	fn          PromptHandler
}

// Server implements a Model Context Protocol (MCP) JSON-RPC 2.0 + SSE server.
type Server struct {
	name    string
	version string

	mu          sync.RWMutex
	tools       map[string]toolDef
	toolOrder   []string
	resources   map[string]resourceDef
	resOrder    []string
	prompts     map[string]promptDef
	promptOrder []string
}

// NewServer creates a new MCP Server with the given server name and version.
func NewServer(name, version string) *Server {
	return &Server{
		name:      name,
		version:   version,
		tools:     make(map[string]toolDef),
		resources: make(map[string]resourceDef),
		prompts:   make(map[string]promptDef),
	}
}

// Tool registers a callable tool with its JSON Schema input definition.
func (s *Server) Tool(name, description string, inputSchema map[string]any, fn ToolHandler) *Server {
	if inputSchema == nil {
		inputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	s.mu.Lock()
	if _, exists := s.tools[name]; !exists {
		s.toolOrder = append(s.toolOrder, name)
	}
	s.tools[name] = toolDef{
		Name:        name,
		Description: description,
		InputSchema: inputSchema,
		fn:          fn,
	}
	s.mu.Unlock()
	return s
}

// Resource registers a readable resource by URI.
func (s *Server) Resource(uri, name, mimeType string, fn ResourceHandler) *Server {
	s.mu.Lock()
	if _, exists := s.resources[uri]; !exists {
		s.resOrder = append(s.resOrder, uri)
	}
	s.resources[uri] = resourceDef{
		URI:      uri,
		Name:     name,
		MimeType: mimeType,
		fn:       fn,
	}
	s.mu.Unlock()
	return s
}

// Prompt registers a named prompt template.
func (s *Server) Prompt(name, description string, fn PromptHandler) *Server {
	s.mu.Lock()
	if _, exists := s.prompts[name]; !exists {
		s.promptOrder = append(s.promptOrder, name)
	}
	s.prompts[name] = promptDef{
		Name:        name,
		Description: description,
		fn:          fn,
	}
	s.mu.Unlock()
	return s
}

// Mount registers the MCP JSON-RPC POST endpoint and SSE GET endpoint on app at path.
func (s *Server) Mount(app *kilat.App, path string) {
	app.POST(path, s.handlePost())
	app.GET(path, s.handleSSE(path))
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) handlePost() kilat.Handler {
	return func(c *kilat.Ctx) error {
		body, err := c.Body()
		if err != nil {
			return c.JSON(http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "failed to read request body"},
			})
		}

		var req rpcRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return c.JSON(http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
		}

		// Notifications (no id) or notifications/initialized return 204.
		if req.Method == "notifications/initialized" || len(req.ID) == 0 || string(req.ID) == "null" {
			return c.SendStatus(http.StatusNoContent)
		}

		ctx := c.Context()
		var result any
		var rpcErr *rpcError

		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
					"prompts":   map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    s.name,
					"version": s.version,
				},
			}
		case "ping":
			result = map[string]any{}
		case "tools/list":
			result = s.listTools()
		case "tools/call":
			result, rpcErr = s.callTool(ctx, req.Params)
		case "resources/list":
			result = s.listResources()
		case "resources/read":
			result, rpcErr = s.readResource(ctx, req.Params)
		case "prompts/list":
			result = s.listPrompts()
		case "prompts/get":
			result, rpcErr = s.getPrompt(ctx, req.Params)
		default:
			rpcErr = &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
		}

		if rpcErr != nil {
			return c.JSON(http.StatusOK, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   rpcErr,
			})
		}

		return c.JSON(http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  result,
		})
	}
}

func (s *Server) listTools() map[string]any {
	s.mu.RLock()
	list := make([]toolDef, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		list = append(list, s.tools[name])
	}
	s.mu.RUnlock()
	return map[string]any{"tools": list}
}

func (s *Server) callTool(ctx context.Context, rawParams json.RawMessage) (any, *rpcError) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || params.Name == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid tools/call params"}
	}

	s.mu.RLock()
	td, ok := s.tools[params.Name]
	s.mu.RUnlock()
	if !ok || td.fn == nil {
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
	}

	out, err := td.fn(ctx, params.Arguments)
	if err != nil {
		return map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": err.Error()},
			},
			"isError": true,
		}, nil
	}

	var text string
	switch v := out.(type) {
	case string:
		text = v
	case []byte:
		text = string(v)
	default:
		b, merr := json.Marshal(v)
		if merr != nil {
			text = fmt.Sprint(v)
		} else {
			text = string(b)
		}
	}

	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
		"isError": false,
	}, nil
}

func (s *Server) listResources() map[string]any {
	s.mu.RLock()
	list := make([]resourceDef, 0, len(s.resOrder))
	for _, uri := range s.resOrder {
		list = append(list, s.resources[uri])
	}
	s.mu.RUnlock()
	return map[string]any{"resources": list}
}

func (s *Server) readResource(ctx context.Context, rawParams json.RawMessage) (any, *rpcError) {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || params.URI == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid resources/read params"}
	}

	s.mu.RLock()
	rd, ok := s.resources[params.URI]
	s.mu.RUnlock()
	if !ok || rd.fn == nil {
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown resource: %s", params.URI)}
	}

	data, mimeType, err := rd.fn(ctx, params.URI)
	if err != nil {
		return nil, &rpcError{Code: -32603, Message: err.Error()}
	}
	if mimeType == "" {
		mimeType = rd.MimeType
	}

	item := map[string]any{
		"uri":      params.URI,
		"mimeType": mimeType,
	}
	if utf8.Valid(data) {
		item["text"] = string(data)
	} else {
		item["blob"] = base64.StdEncoding.EncodeToString(data)
	}

	return map[string]any{
		"contents": []map[string]any{item},
	}, nil
}

func (s *Server) listPrompts() map[string]any {
	s.mu.RLock()
	list := make([]promptDef, 0, len(s.promptOrder))
	for _, name := range s.promptOrder {
		list = append(list, s.prompts[name])
	}
	s.mu.RUnlock()
	return map[string]any{"prompts": list}
}

func (s *Server) getPrompt(ctx context.Context, rawParams json.RawMessage) (any, *rpcError) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil || params.Name == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid prompts/get params"}
	}

	s.mu.RLock()
	pd, ok := s.prompts[params.Name]
	s.mu.RUnlock()
	if !ok || pd.fn == nil {
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown prompt: %s", params.Name)}
	}

	text, err := pd.fn(ctx, params.Arguments)
	if err != nil {
		return nil, &rpcError{Code: -32603, Message: err.Error()}
	}

	return map[string]any{
		"description": pd.Description,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": text,
				},
			},
		},
	}, nil
}

func (s *Server) handleSSE(endpoint string) kilat.Handler {
	return func(c *kilat.Ctx) error {
		if c.Writer == nil {
			return c.SendStatus(http.StatusNotImplemented)
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.WriteHeader(http.StatusOK)

		_, _ = fmt.Fprintf(c.Writer, "event: endpoint\ndata: %s\n\n", endpoint)
		if flusher, ok := c.Writer.(http.Flusher); ok {
			flusher.Flush()
		}

		<-c.Context().Done()
		return nil
	}
}
