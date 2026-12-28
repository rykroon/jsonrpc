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
// notifications). An empty or oversized batch is one Invalid Request. Every
// failure goes through the ErrorHandler and is returned in-band; the error
// return is for marshaling failures.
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
		return marshalResponse(s.errorResponse(ctx, Request{}, err))
	}
	responses := s.serveBatch(ctx, elems)
	if len(responses) == 0 {
		return nil, nil // all notifications: no reply at all, not an empty array
	}
	return marshalResponse(responses)
}

// decodeAndServe decodes one encoded request, a whole message or one batch
// element, and serves it. It is where a request's error, from the decode or
// from ServeRequest, goes to the ErrorHandler and becomes an error Response.
func (s *Server) decodeAndServe(ctx context.Context, data jsontext.Value) Response {
	var req Request
	// No s.opts: server options never apply to the envelope.
	if err := json.Unmarshal(data, &req); err != nil {
		// An id read before the failure lets the client correlate.
		return s.errorResponse(ctx, req, classifyDecodeError(err).Err())
	}
	resp, err := s.ServeRequest(ctx, req)
	if err == nil {
		return resp
	}
	// Only a valid request without an id is a notification; an invalid one is
	// answered with a null id.
	if req.IsNotification() && checkRequest(req) == nil {
		// No reply, but the ErrorHandler still runs so it can log.
		s.handleError(ctx, req, err)
		return Response{}
	}
	return s.errorResponse(ctx, req, err)
}

// errorResponse runs the ErrorHandler and builds the reply to req from it.
func (s *Server) errorResponse(ctx context.Context, req Request, err error) Response {
	return NewErrorResponse(s.handleError(ctx, req, err), req.ID())
}

// handleError runs the ErrorHandler.
func (s *Server) handleError(ctx context.Context, req Request, err error) Error {
	s.mu.RLock()
	h := s.errorHandler
	s.mu.RUnlock()
	return h(ctx, req, err)
}

// classifyDecodeError: an Error wins; malformed JSON is a Parse error; the
// rest is Invalid Request.
func classifyDecodeError(err error) Error {
	if e, ok := FromError(err); ok {
		return e
	}
	if isSyntaxError(err) {
		return NewError(CodeParseError, err.Error())
	}
	// Drop json/v2's *SemanticError framing; the client wants the cause.
	if se, ok := errors.AsType[*json.SemanticError](err); ok && se.Err != nil {
		err = se.Err
	}
	return NewError(CodeInvalidRequest, err.Error())
}

// marshalResponse returns no bytes on failure rather than a partial buffer.
func marshalResponse(v any) (jsontext.Value, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}
