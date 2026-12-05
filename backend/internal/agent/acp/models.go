// Normalizes ACP model inventories, flattens grouped configuration values, and runs inventory RPCs.

package acp

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/caic-xyz/caic/backend/internal/agent"
	"github.com/maruel/genai/acp"
)

// DiscoveryRPC is a bounded, content-free ACP JSON-RPC exchange used only for
// model inventory discovery. Task sessions use the ordered recording handshake.
type DiscoveryRPC struct {
	name  string
	stdin io.Writer
	sc    *bufio.Scanner
	id    int64
}

// NewDiscoveryRPC creates a DiscoveryRPC labeled with name for error context.
func NewDiscoveryRPC(name string, stdin io.Writer, stdout io.Reader) *DiscoveryRPC {
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 4096), 16<<20)
	return &DiscoveryRPC{name: name, stdin: stdin, sc: sc}
}

// Call sends one JSON-RPC request and returns its non-null result.
func (r *DiscoveryRPC) Call(method acp.Method, params any) (jsontext.Value, error) {
	r.id++
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	data, err := MarshalInput(acp.JSONRPCRequest{JSONRPC: "2.0", ID: r.id, Method: method, Params: raw})
	if err != nil {
		return nil, err
	}
	if _, err := r.stdin.Write(data); err != nil {
		return nil, fmt.Errorf("write %s %s: %w", r.name, method, err)
	}
	for r.sc.Scan() {
		var msg acp.JSONRPCMessage
		if err := json.Unmarshal(r.sc.Bytes(), &msg); err != nil {
			return nil, fmt.Errorf("decode %s %s response: %w", r.name, method, err)
		}
		if msg.IsAgentRequest() {
			return nil, fmt.Errorf("unexpected %s inventory request %q", r.name, msg.Method)
		}
		if !msg.IsResponse() {
			continue
		}
		var id int64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			return nil, fmt.Errorf("decode %s response ID: %w", r.name, err)
		}
		if id != r.id {
			continue
		}
		if msg.Error != nil {
			if msg.Error.Message != "" {
				return nil, fmt.Errorf("%s %s failed (JSON-RPC code %d): %s", r.name, method, msg.Error.Code, msg.Error.Message)
			}
			return nil, fmt.Errorf("%s %s failed (JSON-RPC code %d)", r.name, method, msg.Error.Code)
		}
		if len(msg.Result) == 0 || string(msg.Result) == "null" {
			return nil, fmt.Errorf("%s %s response missing result", r.name, method)
		}
		return msg.Result, nil
	}
	return nil, fmt.Errorf("read %s %s: %w", r.name, method, errors.Join(io.ErrUnexpectedEOF, r.sc.Err()))
}

// NormalizeModels sorts and deduplicates native model inventories and effort choices.
func NormalizeModels(models []agent.Model) []agent.Model {
	byID := make(map[string]agent.Model, len(models))
	ids := make([]string, 0, len(models))
	for _, model := range models {
		if model.ID == "" {
			continue
		}
		if _, ok := byID[model.ID]; !ok {
			ids = append(ids, model.ID)
		}
		model.EffortOptions = agent.SortEfforts(model.EffortOptions)
		byID[model.ID] = model
	}

	ids = agent.SortModels(ids)
	normalized := make([]agent.Model, 0, len(ids))
	for _, id := range ids {
		normalized = append(normalized, byID[id])
	}
	return normalized
}

// ConfigValues returns advertised leaf values, preserving native option order.
func ConfigValues(options []acp.ConfigOptionValue) []string {
	var values []string
	for _, option := range options {
		if len(option.Options) > 0 {
			values = append(values, ConfigValues(option.Options)...)
		} else if option.Value != "" {
			values = append(values, option.Value)
		}
	}
	return values
}
