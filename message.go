package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

// MessageServer serves one encoded JSON-RPC message, a request or a batch,
// and returns the reply's bytes, or nil if there is nothing to send. It is the
// server-side mirror of Sender: transports such as jsonrpchttp.Handler hand
// each message they receive to one. *Server implements it; wrap one to add
// message-level behaviour such as logging raw traffic.
type MessageServer interface {
	ServeMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
}

// MessageServerFunc adapts a plain function into a MessageServer, mirroring
// SenderFunc.
type MessageServerFunc func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)

func (f MessageServerFunc) ServeMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return f(ctx, msg)
}

var _ MessageServer = (*Server)(nil)

// ServeMessage decodes one message, a request or a batch, serves it, and
// returns the response bytes, or nil if there is nothing to send (only
// notifications). Every failure is answered in-band; the error return is for
// marshaling failures.
//
// The ErrorHandler decides the reply to an error from ServeRequest. A message
// that does not decode never becomes a Request, so it skips the ErrorHandler:
// malformed JSON is a Parse error, and an invalid request object or an empty or
// oversized batch is an Invalid Request.
//
// Handler panics are not recovered. Under BatchConcurrent, a panic is
// re-raised on the caller's goroutine once the other elements finish.
func (s *Server) ServeMessage(ctx context.Context, data jsontext.Value) (jsontext.Value, error) {
	if data.Kind() != '[' {
		resp := s.decodeAndServe(ctx, data)
		if resp.IsZero() {
			return nil, nil
		}
		return marshalResponse(resp)
	}
	elems, err := s.splitBatch(data)
	if err != nil {
		// A batch-level failure has no request to blame and no id to echo.
		return marshalResponse(NewErrorResponse(messageError(err), ID{}))
	}
	responses := s.serveBatch(ctx, elems)
	if len(responses) == 0 {
		return nil, nil // all notifications: no reply at all, not an empty array
	}
	return marshalResponse(responses)
}

// decodeAndServe decodes one encoded request, a whole message or one batch
// element, and serves it. A decode failure is answered directly; an error from
// ServeRequest goes to the ErrorHandler.
func (s *Server) decodeAndServe(ctx context.Context, data jsontext.Value) Response {
	var req Request
	// No s.opts: server options never apply to the envelope.
	if err := json.Unmarshal(data, &req); err != nil {
		// An id read before the failure lets the client correlate.
		return NewErrorResponse(messageError(err), req.ID())
	}
	resp, err := s.ServeRequest(ctx, req)
	if err == nil {
		return resp
	}
	// Runs even for a notification, which gets no reply, so it can log.
	rpcErr := s.handleError(ctx, req, err)
	// Only a valid request without an id is a notification; an invalid one is
	// answered with a null id.
	if req.IsNotification() && checkRequest(req) == nil {
		return Response{}
	}
	return NewErrorResponse(rpcErr, req.ID())
}

// handleError runs the ErrorHandler.
func (s *Server) handleError(ctx context.Context, req Request, err error) Error {
	s.mu.RLock()
	h := s.errorHandler
	s.mu.RUnlock()
	return h(ctx, req, err)
}

// messageError gives the Error for a message that did not decode: Invalid
// Request for an *InvalidRequestError, otherwise a Parse error.
func messageError(err error) Error {
	if ire, ok := errors.AsType[*InvalidRequestError](err); ok {
		return NewError(CodeInvalidRequest, ire.Err.Error())
	}
	// Drop json/v2's *SemanticError framing; the client wants the cause.
	if se, ok := errors.AsType[*json.SemanticError](err); ok && se.Err != nil {
		err = se.Err
	}
	return NewError(CodeParseError, err.Error())
}

// marshalResponse returns no bytes on failure rather than a partial buffer.
func marshalResponse(v any) (jsontext.Value, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}
