package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
)

// Handler is a typed method: decoded params P in, result R or an error out.
type Handler[P, R any] func(context.Context, P) (R, error)

// RawHandler is a method that takes its params undecoded and returns result
// bytes or an error. A nil result is sent as null, and invalid JSON is an
// error. Must be safe for concurrent use.
type RawHandler func(ctx context.Context, params Params) (jsontext.Value, error)

// RequestHandler serves a whole Request; it is what Middleware wraps.
// Server.ServeRequest has this signature. Must be safe for concurrent use.
type RequestHandler func(ctx context.Context, req Request) (Response, error)

// Raw adapts a Handler into a RawHandler, decoding params into P and encoding
// R under opts. Absent params give the zero P; params that do not fit P are a
// *ParamsError. The Handler's own errors pass through. Use it with
// Server.RegisterRaw to give one method its own options.
func Raw[P, R any](fn Handler[P, R], opts ...json.Options) RawHandler {
	return func(ctx context.Context, params Params) (jsontext.Value, error) {
		var p P
		if err := params.Decode(&p, opts...); err != nil {
			return nil, &ParamsError{Err: err}
		}
		r, err := fn(ctx, p)
		if err != nil {
			return nil, err
		}
		out, err := json.Marshal(r, opts...)
		if err != nil {
			return nil, fmt.Errorf("encoding result: %w", err)
		}
		return out, nil
	}
}

// requestHandler adapts h to a RequestHandler. A notification's result is
// returned too, so middleware can see it; ServeRequest drops it.
func requestHandler(h RawHandler) RequestHandler {
	return func(ctx context.Context, req Request) (Response, error) {
		result, err := h(ctx, req.Params())
		if err != nil {
			return Response{}, err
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

// ErrorHandler turns any error into the Error sent back. ServeMessage calls it
// once per failure, after all middleware; ServeRequest does not call it. req is zero
// if nothing decoded and may be partial after a failed decode. It also runs for
// notifications, so failures can be logged. Must be safe for concurrent use.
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
