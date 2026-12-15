// Borrows native JSON envelope fields for harness dispatch without copying payloads.

package agent

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"

	"github.com/buger/jsonparser"
)

// JSONRPCEnvelope contains the fields used to dispatch native JSON-RPC records.
// ID and Params borrow the input buffer: callers must copy anything retained
// beyond the current ParseOutput call. Native decoding validates consumed
// fields; this probe does not run an additional whole-document validation pass.
type JSONRPCEnvelope struct {
	Method string
	ID     jsontext.Value
	Params jsontext.Value
}

// ParseJSONRPCEnvelope scans the outer fields once, borrowing payloads rather
// than decoding them into [RawMessage] copies.
func ParseJSONRPCEnvelope(line []byte) (JSONRPCEnvelope, error) {
	var env JSONRPCEnvelope
	err := jsonparser.ObjectEach(line, func(key, value []byte, kind jsonparser.ValueType, end int) error {
		switch string(key) {
		case "method":
			if kind == jsonparser.Null {
				return nil
			}
			text, err := decodeJSONString(value, kind)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			env.Method = text
		case "id":
			env.ID = rawJSONValue(line, value, kind, end)
		case "params":
			env.Params = rawJSONValue(line, value, kind, end)
		}
		return nil
	})
	return env, err
}

// JSONField borrows an optional native JSON field. A missing field returns nil.
// The result, including string quotes, is valid only while data remains intact.
func JSONField(data []byte, keys ...string) (jsontext.Value, error) {
	value, kind, end, err := jsonparser.Get(data, keys...)
	if errors.Is(err, jsonparser.KeyPathNotFoundError) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rawJSONValue(data, value, kind, end), nil
}

// JSONString reads an optional native string field, decoding escapes. Missing
// or null fields return an empty string; other value types return an error.
func JSONString(data []byte, keys ...string) (string, error) {
	value, kind, _, err := jsonparser.Get(data, keys...)
	if errors.Is(err, jsonparser.KeyPathNotFoundError) || kind == jsonparser.Null {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return decodeJSONString(value, kind)
}

func decodeJSONString(value []byte, kind jsonparser.ValueType) (string, error) {
	if kind != jsonparser.String {
		return "", fmt.Errorf("JSON field is %v, want string", kind)
	}
	return jsonparser.ParseString(value)
}

func rawJSONValue(data, value []byte, kind jsonparser.ValueType, end int) jsontext.Value {
	if kind == jsonparser.String {
		return data[end-len(value)-2 : end]
	}
	return value
}
