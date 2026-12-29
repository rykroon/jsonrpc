package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func newTestDispatcher() MethodDispatcher {
	md := MethodDispatcher{}
	md.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})
	md.Register("fail", func(context.Context, struct{}) (any, error) { return nil, errDBUnavailable })
	return md
}

func TestMethodDispatcher(t *testing.T) {
	ctx := context.Background()
	md := newTestDispatcher()

	t.Run("success", func(t *testing.T) {
		resp, err := md.HandleRequest(ctx, NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1)))
		require.NoError(t, err)
		require.Equal(t, IntID(1), resp.ID())
		require.JSONEq(t, `{"sum":5}`, string(resp.Result()))
	})

	t.Run("unknown method", func(t *testing.T) {
		resp, err := md.HandleRequest(ctx, NewRequest("missing", Params{}, IntID(1)))
		require.True(t, resp.IsZero())
		requireCode(t, CodeMethodNotFound, err)
	})

	t.Run("bad params", func(t *testing.T) {
		_, err := md.HandleRequest(ctx, NewRequest("add", mustParams(t, []int{1}), IntID(1)))
		_, ok := errors.AsType[*ParamsError](err)
		require.True(t, ok, "got %T", err)
	})

	t.Run("the handler's error is unconverted", func(t *testing.T) {
		for _, req := range []Request{NewRequest("fail", Params{}, IntID(1)), NewNotification("fail", Params{})} {
			_, err := md.HandleRequest(ctx, req)
			require.Same(t, errDBUnavailable, err)
		}
	})

	t.Run("bad names panic", func(t *testing.T) {
		fn := func(context.Context, struct{}) (any, error) { return nil, nil }
		require.Panics(t, func() { md.Register("", fn) })
		require.Panics(t, func() { md.Register("add", fn) })
	})
}

func TestNewMessageHandler(t *testing.T) {
	h := NewMessageHandler(newTestDispatcher())
	for name, tc := range map[string]struct{ msg, want string }{
		"single": {
			`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1}`,
			`{"jsonrpc":"2.0","result":{"sum":3},"id":1}`,
		},
		"an error falls back to DefaultErrorHandler": {
			`{"jsonrpc":"2.0","method":"fail","id":1}`,
			`{"jsonrpc":"2.0","error":{"code":-32603,"message":"db unavailable"},"id":1}`,
		},
		"batch": {
			`[{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1},
			  {"jsonrpc":"2.0","method":"add"},
			  {"jsonrpc":"2.0","method":"missing","id":2}]`,
			`[{"jsonrpc":"2.0","result":{"sum":3},"id":1},
			  {"jsonrpc":"2.0","error":{"code":-32601,"message":"method not found: missing"},"id":2}]`,
		},
		"notification":         {`{"jsonrpc":"2.0","method":"add"}`, ``},
		"failing notification": {`{"jsonrpc":"2.0","method":"fail"}`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := h.HandleMessage(context.Background(), jsontext.Value(tc.msg))
			require.NoError(t, err)
			if tc.want == "" {
				require.Nil(t, out)
				return
			}
			require.JSONEq(t, tc.want, string(out))
		})
	}
}

func TestErrorHandlerMiddleware(t *testing.T) {
	require.Panics(t, func() { ErrorHandlerMiddleware(nil) })

	var seen error
	h := ErrorHandlerMiddleware(func(_ context.Context, _ Request, err error) Error {
		seen = err
		return NewError(CodeServerError, "sanitized")
	})(newTestDispatcher())

	resp, err := h.HandleRequest(context.Background(), NewRequest("fail", Params{}, IntID(1)))
	require.NoError(t, err)
	require.Same(t, errDBUnavailable, seen)
	require.Equal(t, IntID(1), resp.ID())
	e, ok := resp.Error()
	require.True(t, ok)
	require.Equal(t, "sanitized", e.Message())

	seen = nil
	resp, err = h.HandleRequest(context.Background(), NewRequest("add", Params{}, IntID(2)))
	require.NoError(t, err)
	require.NoError(t, seen)
	require.False(t, resp.isError())
}

// The error handler stays outermost whichever of Use and SetErrorHandler is
// called first.
func TestErrorHandlerIsOutermost(t *testing.T) {
	var log []string
	setHandler := func(s *Server) {
		s.SetErrorHandler(func(ctx context.Context, req Request, err error) Error {
			log = append(log, "error handler")
			return DefaultErrorHandler(ctx, req, err)
		})
	}
	use := func(s *Server) {
		s.Use(func(next RequestHandler) RequestHandler {
			return RequestHandlerFunc(func(ctx context.Context, req Request) (Response, error) {
				resp, err := next.HandleRequest(ctx, req)
				require.Error(t, err, "middleware sees the Go error")
				log = append(log, "middleware")
				return resp, err
			})
		})
	}
	for _, configure := range [][]func(*Server){{setHandler, use}, {use, setHandler}} {
		log = nil
		s := NewServer()
		for _, f := range configure {
			f(s)
		}
		code, _, _ := decodeError(t, s, `{"jsonrpc":"2.0","method":"missing","id":1}`)
		require.Equal(t, CodeMethodNotFound, code)
		require.Equal(t, []string{"middleware", "error handler"}, log)
	}
}

func TestInvalidRequestStopsAtMessageLayer(t *testing.T) {
	s := NewServer()
	s.SetErrorHandler(func(context.Context, Request, error) Error {
		t.Error("ErrorHandler ran")
		return Error{}
	})
	s.Use(func(RequestHandler) RequestHandler {
		return RequestHandlerFunc(func(context.Context, Request) (Response, error) {
			t.Error("middleware ran")
			return Response{}, nil
		})
	})
	for _, msg := range []string{
		`{"jsonrpc":"1.0","method":"m","id":1}`,
		`{"jsonrpc":"2.0","id":1}`,
		`{"jsonrpc":"2.0","method":"m","params":1,"id":1}`,
	} {
		code, _, _ := decodeError(t, s, msg)
		require.Equal(t, CodeInvalidRequest, code, msg)
	}
}

func TestRequestFromContext(t *testing.T) {
	_, ok := RequestFromContext(context.Background())
	require.False(t, ok)

	var got Request
	s := NewServer()
	s.Use(func(next RequestHandler) RequestHandler {
		return RequestHandlerFunc(func(ctx context.Context, req Request) (Response, error) {
			if req.Method() == "alias" {
				req = NewRequest("m", req.Params(), req.ID())
			}
			return next.HandleRequest(ctx, req)
		})
	})
	s.Register("m", func(ctx context.Context, _ Params) (any, error) {
		got, ok = RequestFromContext(ctx)
		return nil, nil
	})

	for _, method := range []string{"m", "alias"} {
		want := NewRequest("m", mustParams(t, []int{1}), StringID("a"))
		_, err := s.HandleRequest(context.Background(), NewRequest(method, want.Params(), want.ID()))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, want, got)
	}
}
