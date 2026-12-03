package acp

import (
	"encoding/json"
	"strings"
)

type Object map[string]json.RawMessage

func Raw(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func Decode[T any](data json.RawMessage) (value T) {
	_ = json.Unmarshal(data, &value)
	return value
}

type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func Failure(code int, message string) *Error {
	return &Error{Code: code, Message: message}
}

type Message struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

func ReplyMessage(id, result json.RawMessage, err *Error) Message {
	if err != nil {
		result = nil
	} else if result == nil {
		result = Raw(nil)
	}
	return Message{ID: id, Result: result, Error: err}
}

// AutoApproveResult builds a selected/allow reply for a
// session/request_permission params payload. It reports false when the
// backend offered no allow-kind option, so callers can fall back to
// forwarding the request to the client instead of guessing.
func AutoApproveResult(params json.RawMessage) (json.RawMessage, bool) {
	options := Decode[[]Object](Decode[Object](params)["options"])
	for _, option := range options {
		if !strings.HasPrefix(Decode[string](option["kind"]), "allow") {
			continue
		}
		if id := Decode[string](option["optionId"]); id != "" {
			return Raw(map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": id}}), true
		}
	}
	return nil, false
}
