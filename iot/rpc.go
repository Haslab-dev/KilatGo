package iot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	kilat "github.com/Haslab-dev/KilatGo"
)

const ContentTypeCBOR = "application/cbor"

// RPCHandler handles a single CBOR-RPC method invocation.
type RPCHandler func(ctx context.Context, params any) (any, error)

// RPCServer dispatches lightweight CBOR-encoded RPC calls over HTTP.
type RPCServer struct {
	mu       sync.RWMutex
	handlers map[string]RPCHandler
}

// NewRPCServer creates a new CBOR-RPC server.
func NewRPCServer() *RPCServer {
	return &RPCServer{
		handlers: make(map[string]RPCHandler),
	}
}

// Register binds a method name to an RPCHandler.
func (s *RPCServer) Register(method string, fn RPCHandler) *RPCServer {
	s.mu.Lock()
	s.handlers[method] = fn
	s.mu.Unlock()
	return s
}

// Mount registers the CBOR-RPC POST handler on app at path.
func (s *RPCServer) Mount(app *kilat.App, path string) {
	app.POST(path, s.Handler())
}

// Handler returns the KilatGo handler for CBOR-RPC requests.
func (s *RPCServer) Handler() kilat.Handler {
	return func(c *kilat.Ctx) error {
		body, err := c.Body()
		if err != nil {
			return writeCBORResp(c, http.StatusBadRequest, map[string]any{
				"id":    nil,
				"error": "failed to read request body",
			})
		}

		decoded, err := UnmarshalCBOR(body)
		if err != nil {
			return writeCBORResp(c, http.StatusBadRequest, map[string]any{
				"id":    nil,
				"error": "invalid CBOR payload",
			})
		}

		reqMap, ok := decoded.(map[string]any)
		if !ok {
			return writeCBORResp(c, http.StatusBadRequest, map[string]any{
				"id":    nil,
				"error": "request must be a CBOR map",
			})
		}

		id := reqMap["id"]
		method, _ := reqMap["method"].(string)
		if method == "" {
			return writeCBORResp(c, http.StatusOK, map[string]any{
				"id":    id,
				"error": "missing method",
			})
		}

		s.mu.RLock()
		fn, exists := s.handlers[method]
		s.mu.RUnlock()
		if !exists || fn == nil {
			return writeCBORResp(c, http.StatusOK, map[string]any{
				"id":    id,
				"error": fmt.Sprintf("method not found: %s", method),
			})
		}

		res, callErr := fn(c.Context(), reqMap["params"])
		if callErr != nil {
			return writeCBORResp(c, http.StatusOK, map[string]any{
				"id":    id,
				"error": callErr.Error(),
			})
		}

		return writeCBORResp(c, http.StatusOK, map[string]any{
			"id":     id,
			"result": res,
		})
	}
}

func writeCBORResp(c *kilat.Ctx, status int, payload map[string]any) error {
	raw, err := MarshalCBOR(payload)
	if err != nil {
		return c.Status(http.StatusInternalServerError).SendString("cbor encode error")
	}
	c.Header("Content-Type", ContentTypeCBOR)
	return c.Status(status).SendBytes(raw)
}

// RPCClient invokes remote CBOR-RPC methods over HTTP POST.
type RPCClient struct {
	endpoint string
	client   *http.Client
	seq      atomic.Uint64
}

// NewRPCClient creates a CBOR-RPC client targeting the given HTTP endpoint URL.
func NewRPCClient(endpoint string, httpClient ...*http.Client) *RPCClient {
	hc := http.DefaultClient
	if len(httpClient) > 0 && httpClient[0] != nil {
		hc = httpClient[0]
	}
	return &RPCClient{
		endpoint: endpoint,
		client:   hc,
	}
}

// Call invokes method with params on the remote RPCServer and returns the decoded result.
func (rc *RPCClient) Call(ctx context.Context, method string, params any) (any, error) {
	id := rc.seq.Add(1)
	reqBytes, err := MarshalCBOR(map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rc.endpoint, bytes.NewReader(reqBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ContentTypeCBOR)
	req.Header.Set("Accept", ContentTypeCBOR)

	resp, err := rc.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("iot/rpc: HTTP %d", resp.StatusCode)
	}

	decoded, err := UnmarshalCBOR(respBytes)
	if err != nil {
		return nil, err
	}
	respMap, ok := decoded.(map[string]any)
	if !ok {
		return nil, errors.New("iot/rpc: response must be a CBOR map")
	}
	if errVal, hasErr := respMap["error"]; hasErr && errVal != nil {
		return nil, fmt.Errorf("iot/rpc: %v", errVal)
	}
	return respMap["result"], nil
}
