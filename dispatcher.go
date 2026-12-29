package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
)

// Handler is a typed method: decoded params P in, result R or an error out. For
// undecoded params and a result that is already JSON, use Params as P and
// jsontext.Value as R. RequestFromContext gives the whole Request. Must be safe
// for concurrent use.
type Handler[P, R any] func(context.Context, P) (R, error)

// rawHandler is a Handler with its types erased, so that methods with different
// params and results fit in one map.
type rawHandler func(context.Context, Params) (jsontext.Value, error)

var _ RequestHandler = MethodDispatcher(nil)

// MethodDispatcher maps method names to handlers. It is the innermost
// RequestHandler of a Server, and works without one: serve it with
// NewMessageHandler. Make one with MethodDispatcher{} or make. It is safe for
// concurrent use once its methods are registered.
type MethodDispatcher map[string]rawHandler

// Register installs fn under name, decoding params into P and encoding R under
// opts. Absent params give the zero P; params that do not fit P are a
// *ParamsError. Panics if name is taken or empty.
func (md MethodDispatcher) Register[P, R any](name string, fn Handler[P, R], opts ...json.Options) {
	// An empty method is an invalid request, so such a handler could never run.
	if name == "" {
		panic("jsonrpc: method name must not be empty")
	}
	if _, dup := md[name]; dup {
		panic(fmt.Sprintf("jsonrpc: method %q already registered", name))
	}
	md[name] = func(ctx context.Context, params Params) (jsontext.Value, error) {
		var p P
		if err := params.Decode(&p, opts...); err != nil {
			return nil, err
		}
		r, err := fn(ctx, p)
		if err != nil {
			return nil, err
		}
		result, err := json.Marshal(r, opts...)
		if err != nil {
			return nil, fmt.Errorf("encoding result: %w", err)
		}
		return result, nil
	}
}

// HandleRequest runs the method req names. An unknown method is an error
// carrying a Method not found Error; the handler's own errors pass through. A
// notification gets a Response too, so middleware can see the result; the
// MessageHandler drops it. Handler panics are not recovered.
func (md MethodDispatcher) HandleRequest(ctx context.Context, req Request) (Response, error) {
	h, ok := md[req.Method()]
	if !ok {
		return Response{}, NewError(CodeMethodNotFound, "method not found: "+req.Method()).Err()
	}
	result, err := h(context.WithValue(ctx, requestKey{}, req), req.Params())
	if err != nil {
		return Response{}, err
	}
	return NewSuccessResponse(result, req.ID()), nil
}

// requestKey is the context key for the Request being handled.
type requestKey struct{}

// RequestFromContext returns the Request a Handler is serving, for a method
// that needs its id or name or must know whether it is a notification. It is
// the Request the MethodDispatcher received, after any change middleware made.
// It reports false outside a Handler.
func RequestFromContext(ctx context.Context) (Request, bool) {
	req, ok := ctx.Value(requestKey{}).(Request)
	return req, ok
}
