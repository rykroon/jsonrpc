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

// RawHandler takes a request with its params undecoded and returns result bytes
// or an error; the version and method are already checked. A nil result is
// sent as null, invalid JSON is an error, and Serve returns errors unchanged.
// Middleware passing next a modified Request cannot change dispatch or the
// response id. Must be safe for concurrent use.
type RawHandler func(ctx context.Context, req Request) (jsontext.Value, error)

// Raw adapts a Handler into a RawHandler, decoding params into P and encoding
// R under opts. Absent params give the zero P; params that do not fit P are a
// *ParamsError. The Handler's own errors pass through. Use it with
// Server.RegisterRaw to give one method its own options.
func Raw[P, R any](fn Handler[P, R], opts ...json.Options) RawHandler {
	return func(ctx context.Context, req Request) (jsontext.Value, error) {
		var p P
		if err := req.Params().Decode(&p, opts...); err != nil {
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

// Middleware wraps a RawHandler; mw[0] is outermost.
type Middleware func(next RawHandler) RawHandler

// chain wraps h with mw, applying mw[0] outermost.
func chain(h RawHandler, mw []Middleware) RawHandler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// ErrorHandler turns any error into the Error sent back. ServeMessage calls it
// once per failure, after all middleware; Serve does not call it. req is zero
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
