package jsonrpc

import (
	"context"
	"errors"
)

// Handler is a typed method: decoded params P in, result R or an error out. For
// undecoded params and a result that is already JSON, use Params as P and
// jsontext.Value as R. RequestFromContext gives the whole Request. Must be safe
// for concurrent use.
type Handler[P, R any] func(context.Context, P) (R, error)

// RequestHandler returns the Response to one Request; it is what Middleware
// wraps. MethodDispatcher and Server implement it. One written by hand answers
// with NewSuccessResponse(result, req.ID()) and reports a failure as an error.
// Must be safe for concurrent use.
type RequestHandler interface {
	HandleRequest(ctx context.Context, req Request) (Response, error)
}

// RequestHandlerFunc adapts a plain function into a RequestHandler.
type RequestHandlerFunc func(ctx context.Context, req Request) (Response, error)

func (f RequestHandlerFunc) HandleRequest(ctx context.Context, req Request) (Response, error) {
	return f(ctx, req)
}

// Middleware wraps a RequestHandler. It may pass next a different Request and
// return a different Response, but the reply always carries the id the client
// sent. Report a failure as an error: an error Response returned with a nil
// error is sent as is, skipping the ErrorHandler.
type Middleware func(next RequestHandler) RequestHandler

// chain wraps h with mw, applying mw[0] outermost.
func chain(h RequestHandler, mw []Middleware) RequestHandler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// ErrorHandler turns an error from a RequestHandler into the Error sent back.
// It runs once per failed request, notifications included, so failures can be
// logged. A message that is not a valid request never reaches it. Must be safe
// for concurrent use.
type ErrorHandler func(ctx context.Context, req Request, err error) Error

// ErrorHandlerMiddleware answers every error from next with an error Response
// holding the Error h gives for it, so its own error is always nil. Make it the
// outermost middleware, as Server does with SetErrorHandler's. Panics if h is
// nil.
func ErrorHandlerMiddleware(h ErrorHandler) Middleware {
	if h == nil {
		panic("jsonrpc: ErrorHandlerMiddleware requires a non-nil handler")
	}
	return func(next RequestHandler) RequestHandler {
		return RequestHandlerFunc(func(ctx context.Context, req Request) (Response, error) {
			resp, err := next.HandleRequest(ctx, req)
			if err != nil {
				return NewErrorResponse(h(ctx, req, err), req.ID()), nil
			}
			return resp, nil
		})
	}
}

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
