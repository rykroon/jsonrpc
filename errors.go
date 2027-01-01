package jsonrpc

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
)

var ErrResponseWritten = errors.New("jsonrpc: response already written")
var ErrInvalidResponse = errors.New("jsonrpc: invalid response")

const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
)

type Error struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitzero"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("jsonrpc: %s (code %d)", e.Message, e.Code)
}
