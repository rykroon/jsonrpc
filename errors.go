package jsonrpc

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
)

// ErrInvalidResponse reports a reply that is valid JSON but not a valid
// response to the call: not a response object (no id, both result and error,
// a wrong version, ...), no response at all, or one whose id is not the
// request's. Malformed JSON is reported as a *jsontext.SyntacticError instead.
// Match it with errors.Is.
var ErrInvalidResponse = errors.New("jsonrpc: invalid response")

// ParamsError reports params that do not fit what a method expects.
// Params.Decode, Map, and Slice return it, as does Register's own decode, so
// middleware and an ErrorHandler can match it with errors.AsType and reach the
// cause, usually a *json.SemanticError. Check for it before FromError: the cause
// may itself carry an Error, when P's unmarshaler returned one.
type ParamsError struct {
	Err error
}

func (e *ParamsError) Error() string { return "invalid params: " + e.Err.Error() }

func (e *ParamsError) Unwrap() error { return e.Err }

// InvalidRequestError reports valid JSON that is not a valid request.
// Request.UnmarshalJSONFrom returns it; match it with errors.AsType. Malformed
// JSON is reported as a *jsontext.SyntacticError instead. A Server answers it
// with Invalid Request itself, without the ErrorHandler.
type InvalidRequestError struct {
	Err error
}

func (e *InvalidRequestError) Error() string { return "invalid request: " + e.Err.Error() }

func (e *InvalidRequestError) Unwrap() error { return e.Err }

func invalidRequest(msg string) error {
	return &InvalidRequestError{Err: errors.New(msg)}
}

// invalidResponse wraps ErrInvalidResponse with a detail.
func invalidResponse(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidResponse}, args...)...)
}

// isSyntaxError reports malformed JSON. A duplicate member name is a
// SyntacticError to jsontext but valid JSON grammar, so it is not one.
func isSyntaxError(err error) bool {
	_, ok := errors.AsType[*jsontext.SyntacticError](err)
	return ok && !errors.Is(err, jsontext.ErrDuplicateName)
}
