package codexapp

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
)

type rpcConnectionCallbacks struct {
	Notification func(string, json.RawMessage)
	Request      func(json.RawMessage, string, json.RawMessage) bool
	Error        func(error)
}

type rpcResponse struct {
	Result json.RawMessage
	Error  *rpcError
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type pendingRPC struct {
	method   string
	callback func(rpcResponse) error
}

type rpcConnection struct {
	stdin     io.Writer
	callbacks rpcConnectionCallbacks

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int64
	pending map[int64]pendingRPC
}

func newRPCConnection(stdin io.Writer, callbacks rpcConnectionCallbacks) *rpcConnection {
	return &rpcConnection{
		stdin:     stdin,
		callbacks: callbacks,
		pending:   make(map[int64]pendingRPC),
	}
}

func (c *rpcConnection) request(
	method string,
	params any,
	callback func(rpcResponse) error,
) (int64, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.pending[id] = pendingRPC{method: method, callback: callback}
	c.mu.Unlock()

	if err := c.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return 0, fmt.Errorf("write codex app-server %s request: %w", method, err)
	}
	return id, nil
}

func (c *rpcConnection) notify(method string, params any) error {
	message := map[string]any{"method": method}
	if params != nil {
		message["params"] = params
	}
	if err := c.write(message); err != nil {
		return fmt.Errorf("write codex app-server %s notification: %w", method, err)
	}
	return nil
}

func (c *rpcConnection) handleLine(line string) {
	var message rpcConnectionMessage
	if err := json.Unmarshal([]byte(line), &message); err != nil {
		c.fail(fmt.Errorf("decode codex app-server JSON-RPC: %w", err))
		return
	}
	if message.Method != "" {
		if hasRPCID(message.ID) {
			if c.callbacks.Request != nil && c.callbacks.Request(message.ID, message.Method, message.Params) {
				return
			}
			c.fail(fmt.Errorf("unsupported codex app-server request %q", message.Method))
			return
		}
		if c.callbacks.Notification != nil {
			c.callbacks.Notification(message.Method, message.Params)
		}
		return
	}
	if !hasRPCID(message.ID) {
		c.fail(fmt.Errorf("invalid codex app-server response without id"))
		return
	}

	var id int64
	if err := json.Unmarshal(message.ID, &id); err != nil {
		c.fail(fmt.Errorf("decode codex app-server response id %s: %w", message.ID, err))
		return
	}
	c.mu.Lock()
	pending, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if !ok {
		c.fail(fmt.Errorf("unknown codex app-server response id %d", id))
		return
	}
	if pending.callback == nil {
		return
	}
	if err := pending.callback(rpcResponse{Result: message.Result, Error: message.Error}); err != nil {
		c.fail(fmt.Errorf("handle codex app-server %s response: %w", pending.method, err))
	}
}

func (c *rpcConnection) fail(err error) {
	if err != nil && c.callbacks.Error != nil {
		c.callbacks.Error(err)
	}
}

func (c *rpcConnection) write(message any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	encoded, err := json.Marshal(message)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	_, err = c.stdin.Write(encoded)
	return err
}

type rpcConnectionMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

func hasRPCID(id json.RawMessage) bool {
	value := strings.TrimSpace(string(id))
	return value != "" && value != "null"
}
