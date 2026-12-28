package jsonrpc

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
)

// Handler is a typed method: decoded params P in, result R or an error out. For
// undecoded params and a result that is already JSON, use Params as P and
// jsontext.Value as R. Must be safe for concurrent use.
type Handler[P, R any] func(context.Context, P) (R, error)

// RequestHandler serves a whole Request; it is what Middleware wraps.
// NewRequestHandler makes one from a Handler, and Server.ServeRequest is one.
// One written by hand answers with NewSuccessResponse(result, req.ID()) and
// reports a failure as an error. Must be safe for concurrent use.
type RequestHandler func(ctx context.Context, req Request) (Response, error)

// NewRequestHandler adapts a Handler into a RequestHandler, decoding params into
// P and encoding R under opts. Absent params give the zero P; params that do not
// fit P are a *ParamsError. The Handler's own errors pass through. Use it with
// Server.RegisterRequestHandler to give one method its own options.
//
// A notification gets a Response too, so middleware can see the result;
// Server.ServeRequest drops it.
func NewRequestHandler[P, R any](fn Handler[P, R], opts ...json.Options) RequestHandler {
	return func(ctx context.Context, req Request) (Response, error) {
		var p P
		if err := req.Params().Decode(&p, opts...); err != nil {
			return Response{}, err
		}
		r, err := fn(ctx, p)
		if err != nil {
			return Response{}, err
		}
		result, err := json.Marshal(r, opts...)
		if err != nil {
			return Response{}, fmt.Errorf("encoding result: %w", err)
		}
		return NewSuccessResponse(result, req.ID()), nil
	}
}

// Middleware wraps a RequestHandler; mw[0] is outermost. It may pass next a
// different Request and return a different Response, but ServeRequest always
// answers with the id it received. Report a failure as an error: an error
// Response returned with a nil error is sent as is, skipping the ErrorHandler.
type Middleware func(next RequestHandler) RequestHandler

// chain wraps h with mw, applying mw[0] outermost.
func chain(h RequestHandler, mw []Middleware) RequestHandler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// ErrorHandler turns an error from ServeRequest into the Error sent back.
// ServeMessage calls it once per failed request, after all middleware;
// ServeRequest does not call it. A message that does not decode never reaches
// it, so req is always fully decoded. It also runs for notifications, so
// failures can be logged. Must be safe for concurrent use.
type ErrorHandler func(ctx context.Context, req Request, err error) Error

// DefaultErrorHandler sends a *ParamsError as Invalid params with its cause's
// message, an Error carried by err as-is, and anything else as an Internal
// error with err's message. Install your own to avoid leaking internals.
func DefaultErrorHandler(_ context.Context, _ Request, err error) Error {
	// Before FromError, which would find an Error from P's unmarshaler and send
	// it with its own code.
	if pe, ok := errors.AsType[*ParamsError](err); ok {
		return NewError(CodeInvalidParams, pe.Err.Error())
	}
	if e, ok := FromError(err); ok {
		return e
	}
	return NewError(CodeInternalError, err.Error())
}
