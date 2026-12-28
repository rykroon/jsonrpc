package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMethodNotFound(t *testing.T) {
	s := newTestServer(t)
	c := NewClient(s.Sender())

	req := NewRequest("missing", Params{}, IntID(1))
	resp, err := c.Send(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.isError())
	require.Equal(t, CodeMethodNotFound, resp.error.Code())
}

func TestNotificationProducesNoResponse(t *testing.T) {
	s := NewServer()
	called := make(chan struct{}, 1)
	s.Register("ping", func(_ context.Context, _ struct{}) (struct{}, error) {
		called <- struct{}{}
		return struct{}{}, nil
	})

	resp, err := s.ServeRequest(context.Background(), NewNotification("ping", Params{}))
	require.NoError(t, err)
	require.True(t, resp.IsZero())
	<-called
}

func TestNotificationUnknownMethodProducesNoResponse(t *testing.T) {
	var seen []error
	s := NewServer()
	s.SetErrorHandler(func(ctx context.Context, req Request, err error) Error {
		seen = append(seen, err)
		return DefaultErrorHandler(ctx, req, err)
	})

	resp, err := s.ServeRequest(context.Background(), NewNotification("missing", Params{}))
	require.True(t, resp.IsZero())
	requireCode(t, CodeMethodNotFound, err)
	require.Empty(t, seen, "ServeRequest does not run the ErrorHandler")

	out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"missing"}`))
	require.NoError(t, err)
	require.Nil(t, out)
	require.Len(t, seen, 1, "no reply, but the failure can be logged")
	requireCode(t, CodeMethodNotFound, seen[0])
}

func TestNilResultEncodesAsNull(t *testing.T) {
	s := NewServer()
	s.Register("void", func(_ context.Context, _ Params) (jsontext.Value, error) {
		return nil, nil
	})

	out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"void","id":1}`))
	require.NoError(t, err)
	require.Contains(t, string(out), `"result":null`)
}

func TestInvalidIDNotEchoedOnVersionError(t *testing.T) {
	s := newTestServer(t)
	code, _, id := decodeError(t, s, `{"jsonrpc":"1.0","method":"add","id":{"x":1}}`)
	require.Equal(t, CodeInvalidRequest, code)
	require.True(t, id.IsNull())
}

func TestInvalidJSONRPCVersion(t *testing.T) {
	s := NewServer()
	resp, err := s.ServeRequest(context.Background(), Request{
		jsonrpc: "1.0",
		method:  "anything",
		id:      IntID(1),
	})
	require.True(t, resp.IsZero())
	requireCode(t, CodeInvalidRequest, err)
}

// An invalid request is not a notification, so it is answered even without an
// id, and the reply's id is null.
func TestInvalidRequestWithoutIDIsAnswered(t *testing.T) {
	s := newTestServer(t)
	for _, msg := range []string{
		`{"jsonrpc":"1.0","method":"add"}`,
		`{"method":"add"}`,
		`{"jsonrpc":"2.0"}`,
	} {
		code, _, id := decodeError(t, s, msg)
		require.Equal(t, CodeInvalidRequest, code, msg)
		require.True(t, id.IsNull(), msg)

		out, err := s.ServeMessage(context.Background(), []byte("["+msg+"]"))
		require.NoError(t, err)
		resps := decodeResponses(t, out)
		require.Len(t, resps, 1, msg)
		require.Equal(t, CodeInvalidRequest, resps[0].error.Code(), msg)
		require.True(t, resps[0].id.IsNull(), msg)
	}
}

// requireCode asserts that err carries an Error with the given code.
func requireCode(t *testing.T, code int, err error) {
	t.Helper()
	e, ok := FromError(err)
	require.True(t, ok, "expected an Error, got %T: %v", err, err)
	require.Equal(t, code, e.Code())
}

func TestServeReturnsResponseShapes(t *testing.T) {
	s := newTestServer(t)

	ok, err := s.ServeRequest(context.Background(), NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1)))
	require.NoError(t, err)
	require.False(t, ok.isError())
	require.JSONEq(t, `{"sum":5}`, string(ok.result))

	bad, err := s.ServeRequest(context.Background(), NewRequest("missing", Params{}, IntID(1)))
	require.True(t, bad.IsZero(), "a failure is the error, not an error response")
	requireCode(t, CodeMethodNotFound, err)

	out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"missing","id":1}`))
	require.NoError(t, err)
	resp := decodeResponse(t, out)
	require.True(t, resp.isError())
	require.Nil(t, resp.result, "an error response carries no result")
	require.NoError(t, resp.DecodeResult(new(addResult)), "there is no result to decode")
}

func TestServeReturnsTheOriginalError(t *testing.T) {
	s := NewServer()
	s.SetErrorHandler(func(context.Context, Request, error) Error {
		t.Error("ServeRequest ran the ErrorHandler")
		return Error{}
	})
	s.Register("lookup", func(context.Context, struct{}) (any, error) { return nil, errDBUnavailable })

	for _, req := range []Request{
		NewRequest("lookup", Params{}, IntID(1)),
		NewNotification("lookup", Params{}),
	} {
		resp, err := s.ServeRequest(context.Background(), req)
		require.True(t, resp.IsZero())
		require.Same(t, errDBUnavailable, err)
	}
}

func TestMessageServerSingleRequest(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1}`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resp := decodeResponse(t, out)
	require.False(t, resp.isError())
	require.JSONEq(t, `{"sum":3}`, string(resp.result))
	require.JSONEq(t, "1", resp.id.String())
}

func TestMessageServerNotification(t *testing.T) {
	s := NewServer()
	called := make(chan struct{}, 1)
	s.Register("ping", func(_ context.Context, _ struct{}) (struct{}, error) {
		called <- struct{}{}
		return struct{}{}, nil
	})
	data := []byte(`{"jsonrpc":"2.0","method":"ping"}`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)
	require.Nil(t, out)
	<-called
}

func TestMessageServerParseError(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`{not valid json`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resp := decodeResponse(t, out)
	require.True(t, resp.isError())
	require.Equal(t, CodeParseError, resp.error.Code())
	require.JSONEq(t, "null", resp.id.String())
}

func TestBatchTwoCalls(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`[
		{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1},
		{"jsonrpc":"2.0","method":"add","params":{"a":10,"b":20},"id":2}
	]`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resps := decodeResponses(t, out)
	require.Len(t, resps, 2)
	require.False(t, resps[0].isError())
	require.JSONEq(t, "1", resps[0].id.String())
	require.JSONEq(t, `{"sum":3}`, string(resps[0].result))
	require.False(t, resps[1].isError())
	require.JSONEq(t, "2", resps[1].id.String())
	require.JSONEq(t, `{"sum":30}`, string(resps[1].result))
}

func TestBatchMixedCallsAndNotifications(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`[
		{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2}},
		{"jsonrpc":"2.0","method":"add","params":{"a":2,"b":3},"id":7}
	]`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resps := decodeResponses(t, out)
	require.Len(t, resps, 1)
	require.JSONEq(t, "7", resps[0].id.String())
	require.JSONEq(t, `{"sum":5}`, string(resps[0].result))
}

func TestBatchAllNotificationsProducesNoReply(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`[
		{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2}},
		{"jsonrpc":"2.0","method":"missing"}
	]`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)
	require.Nil(t, out)
}

func TestBatchEmptyIsSingleError(t *testing.T) {
	s := newTestServer(t)
	out, err := s.ServeMessage(context.Background(), []byte(`[]`))
	require.NoError(t, err)

	// The spec answers an empty batch with one Response object, not an array.
	resp := decodeResponse(t, out)
	require.True(t, resp.isError())
	require.Equal(t, CodeInvalidRequest, resp.error.Code())
	require.JSONEq(t, "null", resp.id.String())
}

func TestBatchInvalidElements(t *testing.T) {
	s := newTestServer(t)

	t.Run("single invalid element", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), []byte(`[1]`))
		require.NoError(t, err)

		resps := decodeResponses(t, out)
		require.Len(t, resps, 1)
		require.True(t, resps[0].isError())
		require.Equal(t, CodeInvalidRequest, resps[0].error.Code())
		require.JSONEq(t, "null", resps[0].id.String())
	})

	t.Run("three invalid elements", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), []byte(`[1,2,3]`))
		require.NoError(t, err)

		resps := decodeResponses(t, out)
		require.Len(t, resps, 3)
		for _, r := range resps {
			require.True(t, r.isError())
			require.Equal(t, CodeInvalidRequest, r.error.Code())
		}
	})
}

func TestBatchMaxSize(t *testing.T) {
	newLimited := func(t *testing.T, limit int) (*Server, *int) {
		t.Helper()
		calls := new(int)
		s := NewServer()
		s.SetMaxBatchSize(limit)
		s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
			*calls++
			return addResult{Sum: p.A + p.B}, nil
		})
		return s, calls
	}
	call := func(id int) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","method":"add","params":{"a":%d,"b":1},"id":%d}`, id, id)
	}
	const note = `{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":1}}`

	t.Run("at the limit is served", func(t *testing.T) {
		s, calls := newLimited(t, 2)
		out, err := s.ServeMessage(context.Background(), []byte("["+call(1)+","+call(2)+"]"))
		require.NoError(t, err)
		require.Len(t, decodeResponses(t, out), 2)
		require.Equal(t, 2, *calls)
	})

	t.Run("over the limit is one Invalid Request", func(t *testing.T) {
		s, calls := newLimited(t, 2)
		out, err := s.ServeMessage(context.Background(), []byte("["+call(1)+","+call(2)+","+call(3)+"]"))
		require.NoError(t, err)

		// One Response object, like an empty batch, not an array.
		resp := decodeResponse(t, out)
		require.True(t, resp.isError())
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
		require.JSONEq(t, "null", resp.id.String())
		require.Zero(t, *calls, "no handler runs")
	})

	t.Run("over the limit with only notifications still errors", func(t *testing.T) {
		s, calls := newLimited(t, 2)
		out, err := s.ServeMessage(context.Background(), []byte("["+note+","+note+","+note+"]"))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
		require.Zero(t, *calls)
	})

	t.Run("error handler gets a zero request", func(t *testing.T) {
		var called bool
		s := NewServer()
		s.SetMaxBatchSize(1)
		s.SetErrorHandler(func(_ context.Context, req Request, _ error) Error {
			called = true
			require.Zero(t, req)
			return NewError(CodeServerError, "rejected")
		})
		code, _, _ := decodeError(t, s, "["+call(1)+","+call(2)+"]")
		require.True(t, called)
		require.Equal(t, CodeServerError, code)
	})

	batchOf := func(n int) []byte {
		elems := make([]string, n)
		for i := range elems {
			elems[i] = call(i + 1)
		}
		return []byte("[" + strings.Join(elems, ",") + "]")
	}

	t.Run("default is DefaultMaxBatchSize", func(t *testing.T) {
		// No SetMaxBatchSize call: NewServer's default applies.
		s := NewServer()
		calls := 0
		s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
			calls++
			return addResult{Sum: p.A + p.B}, nil
		})

		out, err := s.ServeMessage(context.Background(), batchOf(DefaultMaxBatchSize))
		require.NoError(t, err)
		require.Len(t, decodeResponses(t, out), DefaultMaxBatchSize)

		calls = 0
		out, err = s.ServeMessage(context.Background(), batchOf(DefaultMaxBatchSize+1))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.True(t, resp.isError())
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
		require.JSONEq(t, "null", resp.id.String())
		require.Zero(t, calls, "no handler runs")
	})

	t.Run("zero means no limit", func(t *testing.T) {
		s, calls := newLimited(t, 0)
		out, err := s.ServeMessage(context.Background(), batchOf(1000))
		require.NoError(t, err)
		require.Len(t, decodeResponses(t, out), 1000)
		require.Equal(t, 1000, *calls)
	})

	t.Run("negative panics", func(t *testing.T) {
		require.Panics(t, func() { NewServer().SetMaxBatchSize(-1) })
	})

	t.Run("after Register panics", func(t *testing.T) {
		s := newTestServer(t)
		require.Panics(t, func() { s.SetMaxBatchSize(10) })
	})
}

func TestBatchMalformedJSONIsSingleParseError(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`[{"jsonrpc":"2.0","method":"add","id":1},{"jsonrpc":`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resp := decodeResponse(t, out)
	require.True(t, resp.isError())
	require.Equal(t, CodeParseError, resp.error.Code())
	require.JSONEq(t, "null", resp.id.String())
}

func TestBatchMixedValidAndInvalid(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`[
		{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":"ok"},
		"garbage",
		{"jsonrpc":"2.0","method":"add","params":{"a":0,"b":0}},
		{"jsonrpc":"1.0","method":"add","id":9}
	]`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resps := decodeResponses(t, out)
	// The notification is omitted; the valid call, the garbage element, and
	// the bad-version request each produce an entry, in request order.
	require.Len(t, resps, 3)

	require.False(t, resps[0].isError())
	require.JSONEq(t, `"ok"`, resps[0].id.String())
	require.JSONEq(t, `{"sum":3}`, string(resps[0].result))

	require.True(t, resps[1].isError())
	require.Equal(t, CodeInvalidRequest, resps[1].error.Code())
	require.JSONEq(t, "null", resps[1].id.String())

	require.True(t, resps[2].isError())
	require.Equal(t, CodeInvalidRequest, resps[2].error.Code())
	require.JSONEq(t, "9", resps[2].id.String())
}

func TestMessageServerInvalidShape(t *testing.T) {
	s := newTestServer(t)
	data := []byte(`12345`)
	out, err := s.ServeMessage(context.Background(), data)
	require.NoError(t, err)

	resp := decodeResponse(t, out)
	require.True(t, resp.isError())
	require.Equal(t, CodeInvalidRequest, resp.error.Code())
}

func TestServerRejectsInvalidIDs(t *testing.T) {
	s := newTestServer(t)

	cases := []struct {
		name string
		id   string
	}{
		{"bool true", "true"},
		{"bool false", "false"},
		{"object", `{"x":1}`},
		{"array", "[1,2,3]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, msg, id := decodeError(t, s, `{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":`+tc.id+`}`)
			require.Equal(t, CodeInvalidRequest, code)
			require.Contains(t, msg, "id")
			require.True(t, id.IsNull())
		})
	}
}

func TestServerAcceptsValidIDs(t *testing.T) {
	s := newTestServer(t)

	cases := []struct {
		name string
		id   string
	}{
		{"positive int", "42"},
		{"negative int", "-7"},
		{"zero", "0"},
		{"string", `"abc"`},
		{"empty string", `""`},
		{"large uint64", "18446744073709551615"},
		{"float", "1.5"},
		{"exponential", "1e2"},
		{"null", "null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.ServeMessage(context.Background(),
				[]byte(`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":`+tc.id+`}`))
			require.NoError(t, err)
			resp := decodeResponse(t, out)
			require.False(t, resp.isError())
			require.JSONEq(t, tc.id, resp.id.String())
		})
	}
}

func TestRawWithHandlerValidation(t *testing.T) {
	s := NewServer()
	// Validation lives in the handler, next to the code that depends on it,
	// and owns the full Error including structured Data. The decode above it
	// only reports params that do not fit P.
	add := NewRequestHandler(func(_ context.Context, p addParams) (addResult, error) {
		if p.A < 0 || p.B < 0 {
			return addResult{}, withData(NewError(CodeInvalidParams, "operands must be non-negative"),
				map[string]any{"a": p.A, "b": p.B}).Err()
		}
		return addResult{Sum: p.A + p.B}, nil
	})
	// It installs like any other RequestHandler, per-method middleware
	// included.
	var log []string
	s.RegisterRequestHandler("add", add, tagMiddleware("mw", &log))

	c := NewClient(s.Sender())

	resp, err := c.Send(context.Background(), NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1)))
	require.NoError(t, err)
	require.False(t, resp.isError())
	var ok addResult
	require.NoError(t, resp.DecodeResult(&ok))
	require.Equal(t, 5, ok.Sum)

	resp, err = c.Send(context.Background(), NewRequest("add", mustParams(t, addParams{A: -1, B: 3}), IntID(2)))
	require.NoError(t, err)
	require.True(t, resp.isError())
	require.Equal(t, CodeInvalidParams, resp.error.Code())

	var detail map[string]int
	require.NoError(t, resp.error.DecodeData(&detail))
	require.Equal(t, -1, detail["a"])
	require.Equal(t, 3, detail["b"])

	require.Equal(t, []string{"mw", "mw"}, log, "middleware ran on both calls")
}

// tagMiddleware appends its name to *log when the request passes through,
// letting tests assert ordering of the wrapping.
func tagMiddleware(name string, log *[]string) Middleware {
	return func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			*log = append(*log, name)
			return next(ctx, req)
		}
	}
}

func TestMiddlewareSeesRequest(t *testing.T) {
	type seen struct {
		method string
		id     ID
		notif  bool
		params string
	}
	var got []seen
	s := NewServer()
	s.Use(func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			got = append(got, seen{req.Method(), req.ID(), req.IsNotification(), req.Params().String()})
			return next(ctx, req)
		}
	})
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})
	s.Register("ping", func(context.Context, struct{}) (any, error) { return nil, nil })

	resp, err := s.ServeRequest(context.Background(), NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), StringID("a")))
	require.NoError(t, err)
	require.Equal(t, StringID("a"), resp.ID())
	resp, err = s.ServeRequest(context.Background(), NewNotification("ping", Params{}))
	require.NoError(t, err)
	require.True(t, resp.IsZero())

	require.Equal(t, []seen{
		{"add", StringID("a"), false, `{"a":2,"b":3}`},
		{"ping", ID{}, true, ""},
	}, got)
}

func TestMiddlewareReplacementRequestDoesNotChangeResponseID(t *testing.T) {
	s := NewServer()
	s.Use(func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			return next(ctx, NewRequest(req.Method(), req.Params(), IntID(99)))
		}
	})
	var innerID ID
	s.Register("echo", func(context.Context, Params) (jsontext.Value, error) {
		return jsontext.Value(`true`), nil
	}, func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			innerID = req.ID()
			return next(ctx, req)
		}
	})

	resp, err := s.ServeRequest(context.Background(), NewRequest("echo", Params{}, IntID(1)))
	require.NoError(t, err)
	require.Equal(t, IntID(99), innerID)
	require.Equal(t, IntID(1), resp.ID())
}

// respondWith is middleware that answers with resp without calling next.
func respondWith(resp Response) Middleware {
	return func(RequestHandler) RequestHandler {
		return func(context.Context, Request) (Response, error) { return resp, nil }
	}
}

func TestUseMiddlewareSeesMethodNotFound(t *testing.T) {
	var seen []error
	var methodLog []string
	s := NewServer()
	s.Use(func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			resp, err := next(ctx, req)
			seen = append(seen, err)
			return resp, err
		}
	})
	s.Register("ping", func(context.Context, struct{}) (any, error) { return nil, nil },
		tagMiddleware("method", &methodLog))

	for _, req := range []Request{
		NewRequest("missing", Params{}, IntID(1)),
		NewNotification("missing", Params{}),
	} {
		_, err := s.ServeRequest(context.Background(), req)
		require.Error(t, err)
	}
	require.Len(t, seen, 2)
	for _, err := range seen {
		requireCode(t, CodeMethodNotFound, err)
	}
	require.Empty(t, methodLog, "per-method middleware wraps only its method")
}

func TestUseMiddlewareReroutes(t *testing.T) {
	s := NewServer()
	s.Use(func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			if req.Method() == "sum" {
				req = NewRequest("add", req.Params(), req.ID())
			}
			return next(ctx, req)
		}
	})
	s.Register("add", func(_ context.Context, p addParams) (int, error) { return p.A + p.B, nil })

	resp, err := s.ServeRequest(context.Background(), NewRequest("sum", mustParams(t, addParams{A: 2, B: 3}), IntID(1)))
	require.NoError(t, err)
	require.Equal(t, IntID(1), resp.ID())
	require.JSONEq(t, `5`, string(resp.Result()))
}

func TestUseMiddlewareSkippedForInvalidRequest(t *testing.T) {
	var log []string
	s := NewServer()
	s.Use(tagMiddleware("mw", &log))

	for _, msg := range []string{
		`{"jsonrpc":"1.0","method":"m","id":1}`,
		`{"jsonrpc":"2.0","id":1}`,
	} {
		code, _, _ := decodeError(t, s, msg)
		require.Equal(t, CodeInvalidRequest, code)
	}
	require.Empty(t, log)
}

func TestMiddlewareResponse(t *testing.T) {
	newServer := func(mw Middleware) *Server {
		s := NewServer()
		s.Register("m", func(context.Context, struct{}) (int, error) { return 1, nil }, mw)
		return s
	}
	req := NewRequest("m", Params{}, IntID(1))

	t.Run("short circuit gets the request's id", func(t *testing.T) {
		s := newServer(respondWith(NewSuccessResponse(jsontext.Value(`"cached"`), IntID(99))))
		resp, err := s.ServeRequest(context.Background(), req)
		require.NoError(t, err)
		require.Equal(t, IntID(1), resp.ID())
		require.JSONEq(t, `"cached"`, string(resp.Result()))
	})

	t.Run("result can be replaced", func(t *testing.T) {
		s := newServer(func(next RequestHandler) RequestHandler {
			return func(ctx context.Context, req Request) (Response, error) {
				resp, err := next(ctx, req)
				if err != nil {
					return Response{}, err
				}
				return NewSuccessResponse(jsontext.Value(`[`+string(resp.Result())+`]`), req.ID()), nil
			}
		})
		resp, err := s.ServeRequest(context.Background(), req)
		require.NoError(t, err)
		require.JSONEq(t, `[1]`, string(resp.Result()))
	})

	t.Run("error response skips the ErrorHandler", func(t *testing.T) {
		s := NewServer()
		s.SetErrorHandler(func(context.Context, Request, error) Error {
			t.Error("ErrorHandler ran")
			return Error{}
		})
		s.Use(respondWith(NewErrorResponse(NewError(CodeServerError, "busy"), ID{})))
		out, err := s.ServeMessage(context.Background(), jsontext.Value(`{"jsonrpc":"2.0","method":"m","id":1}`))
		require.NoError(t, err)
		require.JSONEq(t, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"busy"},"id":1}`, string(out))
	})

	t.Run("zero response to a request is an error", func(t *testing.T) {
		code, _, id := decodeError(t, newServer(respondWith(Response{})), `{"jsonrpc":"2.0","method":"m","id":1}`)
		require.Equal(t, CodeInternalError, code)
		require.Equal(t, IntID(1), id)
	})

	t.Run("response to a notification is dropped", func(t *testing.T) {
		s := newServer(respondWith(NewSuccessResponse(nil, IntID(1))))
		out, err := s.ServeMessage(context.Background(), jsontext.Value(`{"jsonrpc":"2.0","method":"m"}`))
		require.NoError(t, err)
		require.Nil(t, out)
	})

	t.Run("invalid JSON fails only its batch element", func(t *testing.T) {
		s := newServer(respondWith(NewSuccessResponse(jsontext.Value(`{"a":`), IntID(1))))
		s.Register("ok", func(context.Context, struct{}) (int, error) { return 1, nil })
		out, err := s.ServeMessage(context.Background(),
			jsontext.Value(`[{"jsonrpc":"2.0","method":"m","id":1},{"jsonrpc":"2.0","method":"ok","id":2}]`))
		require.NoError(t, err)
		responses, err := DecodeResponses(out)
		require.NoError(t, err)
		require.Len(t, responses, 2)
		e, isErr := responses[0].Error()
		require.True(t, isErr)
		require.Equal(t, CodeInternalError, e.Code())
		require.JSONEq(t, `1`, string(responses[1].Result()))
	})
}

// TestHandlerRawJSON: Params and jsontext.Value make a Handler that neither
// decodes its params nor builds a Go result.
func TestHandlerRawJSON(t *testing.T) {
	s := NewServer()
	s.Register("echo", func(_ context.Context, p Params) (jsontext.Value, error) { return p.Bytes(), nil })

	for params, want := range map[string]string{
		`,"params":{"b":1.50,"a":[1]}`: `{"b":1.50,"a":[1]}`,
		`,"params":[1,2]`:              `[1,2]`,
		``:                             `null`,
	} {
		out, err := s.ServeMessage(context.Background(),
			jsontext.Value(`{"jsonrpc":"2.0","method":"echo"`+params+`,"id":1}`))
		require.NoError(t, err)
		require.Equal(t, `{"jsonrpc":"2.0","result":`+want+`,"id":1}`, string(out))
	}
}

// TestRegisterRequestHandlerForwards mounts one server's method on another.
func TestRegisterRequestHandlerForwards(t *testing.T) {
	outer := NewServer()
	outer.RegisterRequestHandler("add", newTestServer(t).ServeRequest)

	resp, err := outer.ServeRequest(context.Background(), NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1)))
	require.NoError(t, err)
	require.Equal(t, IntID(1), resp.ID())
	require.JSONEq(t, `{"sum":5}`, string(resp.Result()))

	resp, err = outer.ServeRequest(context.Background(), NewNotification("add", mustParams(t, addParams{A: 2, B: 3})))
	require.NoError(t, err)
	require.True(t, resp.IsZero())
}

type authKey struct{}

func TestRegisterMiddlewareRunsBeforeDecode(t *testing.T) {
	s := NewServer()
	// Cross-cutting middleware that rejects on the raw layer without ever
	// decoding into P — the concern middleware is for, now that params
	// validation belongs to the handler.
	requireAuth := func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			if ctx.Value(authKey{}) != "secret" {
				return Response{}, NewError(CodeServerError, "unauthorized").Err()
			}
			return next(ctx, req)
		}
	}
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	}, requireAuth)

	c := NewClient(s.Sender())
	authed := context.WithValue(context.Background(), authKey{}, "secret")

	resp, err := c.Send(authed, NewRequest("add", mustParams(t, addParams{A: 2, B: 3}), IntID(1)))
	require.NoError(t, err)
	require.False(t, resp.isError())
	var ok addResult
	require.NoError(t, resp.DecodeResult(&ok))
	require.Equal(t, 5, ok.Sum)

	// Unauthorized, and with params that could not decode into P either. The
	// middleware's error is what comes back, so it ran before the decode.
	resp, err = c.Send(context.Background(), NewRequest("add", mustParams(t, jsontext.Value(`{"a":"x"}`)), IntID(2)))
	require.NoError(t, err)
	require.True(t, resp.isError())
	require.Equal(t, CodeServerError, resp.error.Code())
	require.Equal(t, "unauthorized", resp.error.Message())
}

func TestMiddlewareOrdering(t *testing.T) {
	var log []string
	s := NewServer()
	s.Use(tagMiddleware("server1", &log), tagMiddleware("server2", &log))
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		log = append(log, "handler")
		return addResult{Sum: p.A + p.B}, nil
	}, tagMiddleware("method1", &log), tagMiddleware("method2", &log))

	c := NewClient(s.Sender())
	resp, err := c.Send(context.Background(), NewRequest("add", mustParams(t, addParams{A: 1, B: 1}), IntID(1)))
	require.NoError(t, err)
	require.False(t, resp.isError())
	// Server middleware wraps around per-method middleware; mw[0] is outermost.
	require.Equal(t, []string{"server1", "server2", "method1", "method2", "handler"}, log)
}

// TestRegisterRejectsEmptyName: ServeRequest rejects method "" as a missing method
// before the map lookup, so an empty registration is unreachable code.
func TestRegisterRejectsEmptyName(t *testing.T) {
	s := NewServer()
	require.Panics(t, func() {
		s.Register("", func(context.Context, struct{}) (int, error) { return 1, nil })
	})
	require.Panics(t, func() {
		s.RegisterRequestHandler("", func(context.Context, Request) (Response, error) { return Response{}, nil })
	})
}

func TestUseAfterRegisterPanics(t *testing.T) {
	s := NewServer()
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})
	require.Panics(t, func() {
		s.Use(func(next RequestHandler) RequestHandler { return next })
	})
}

func TestProtocolErrorsCarryTheCauseAsMessage(t *testing.T) {
	s := newTestServer(t)

	out, err := s.ServeMessage(context.Background(), []byte(`{not valid json`))
	require.NoError(t, err)
	resp := decodeResponse(t, out)
	require.Equal(t, CodeParseError, resp.error.Code())
	require.NotEmpty(t, resp.error.Message())
	require.Empty(t, resp.error.Data(), "library errors attach no Data")

	_, err = s.ServeRequest(context.Background(), NewRequest("missing", Params{}, IntID(1)))
	e, ok := FromError(err)
	require.True(t, ok)
	require.Equal(t, CodeMethodNotFound, e.Code())
	require.Contains(t, e.Message(), "missing")
	require.Empty(t, e.Data(), "library errors attach no Data")
}

func TestDuplicateMemberNamesRejected(t *testing.T) {
	s := newTestServer(t)

	t.Run("duplicate on envelope", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"2.0","method":"add","method":"boom","id":1}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.True(t, resp.isError())
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
	})

	t.Run("duplicate inside params", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"2.0","method":"add","params":{"a":1,"a":2,"b":3},"id":1}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.True(t, resp.isError())
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
	})

	t.Run("duplicate params via ServeRequest go through the typed decode", func(t *testing.T) {
		// A transport calling ServeRequest directly may not have tokenized params;
		// the typed pipeline still rejects duplicates, as a ParamsError.
		_, err := s.ServeRequest(context.Background(), Request{
			jsonrpc: Version,
			method:  "add",
			// NewParams would reject the duplicate, so build it directly.
			params: Params{value: jsontext.Value(`{"a":1,"a":2}`)},
			id:     IntID(1),
		})
		pe, ok := errors.AsType[*ParamsError](err)
		require.True(t, ok, "got %T", err)
		_, ok = errors.AsType[*jsontext.SyntacticError](pe)
		require.True(t, ok, "got %T", pe.Err)
	})

	t.Run("duplicate in one batch element fails only that element", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), []byte(`[
			{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1},
			{"jsonrpc":"2.0","method":"add","method":"boom","id":2}
		]`))
		require.NoError(t, err)
		resps := decodeResponses(t, out)
		require.Len(t, resps, 2)
		require.False(t, resps[0].isError())
		require.JSONEq(t, `{"sum":3}`, string(resps[0].result))
		require.True(t, resps[1].isError())
		require.Equal(t, CodeInvalidRequest, resps[1].error.Code())
		// The offending element's id cannot be trusted, so the entry has id null.
		require.JSONEq(t, "null", resps[1].id.String())
	})
}

func TestEnvelopeStrictness(t *testing.T) {
	s := newTestServer(t)

	t.Run("unknown envelope member tolerated", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1,"extra":true}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.False(t, resp.isError())
		require.JSONEq(t, `{"sum":3}`, string(resp.result))
	})

	t.Run("unknown member inside params tolerated", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2,"ignored":9},"id":1}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.False(t, resp.isError())
		require.JSONEq(t, `{"sum":3}`, string(resp.result))
	})
}

// decodeError runs one message through ServeMessage and returns the single
// error response's code and message.
func decodeError(t *testing.T, s *Server, msg string) (int, string, ID) {
	t.Helper()
	out, err := s.ServeMessage(context.Background(), []byte(msg))
	require.NoError(t, err)
	resp := decodeResponse(t, out)
	require.True(t, resp.isError(), "expected an error response for %s", msg)
	return resp.error.Code(), resp.error.Message(), resp.id
}

func TestDefaultDecoderRejections(t *testing.T) {
	s := newTestServer(t)

	cases := []struct {
		name    string
		msg     string
		code    int
		message string
	}{
		{"number at top level", `5`, CodeInvalidRequest, "request must be a JSON object"},
		{"string at top level", `"hi"`, CodeInvalidRequest, "request must be a JSON object"},
		{"bool at top level", `true`, CodeInvalidRequest, "request must be a JSON object"},
		{"null at top level", `null`, CodeInvalidRequest, "request must be a JSON object"},
		{"non-string jsonrpc", `{"jsonrpc":2,"method":"add","id":1}`, CodeInvalidRequest, "jsonrpc must be a string"},
		{"non-string method", `{"jsonrpc":"2.0","method":5,"id":1}`, CodeInvalidRequest, "method must be a string"},
		{"scalar params", `{"jsonrpc":"2.0","method":"add","params":5,"id":1}`, CodeInvalidRequest, "params must be an object or array"},
		{"string params", `{"jsonrpc":"2.0","method":"add","params":"ping","id":1}`, CodeInvalidRequest, "params must be an object or array"},
		{"bool params", `{"jsonrpc":"2.0","method":"add","params":true,"id":1}`, CodeInvalidRequest, "params must be an object or array"},
		{"null params", `{"jsonrpc":"2.0","method":"add","params":null,"id":1}`, CodeInvalidRequest, "params must be an object or array"},
		{"empty message", ``, CodeParseError, ""},
		{"truncated message", `{"jsonrpc":`, CodeParseError, ""},
		{"trailing value", `{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1} {"jsonrpc":"2.0"}`, CodeParseError, ""},
		{"trailing garbage", `{"jsonrpc":"2.0","method":"add","id":1} !`, CodeParseError, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, message, _ := decodeError(t, s, tc.msg)
			require.Equal(t, tc.code, code)
			if tc.message != "" {
				require.Equal(t, tc.message, message)
			} else {
				require.NotEmpty(t, message)
			}
		})
	}
}

func TestDefaultDecoderAcceptsBothParamsShapes(t *testing.T) {
	s := NewServer()
	s.Register("byName", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})
	s.Register("byPosition", func(_ context.Context, p []int) (addResult, error) {
		return addResult{Sum: p[0] + p[1]}, nil
	})

	for _, msg := range []string{
		`{"jsonrpc":"2.0","method":"byName","params":{"a":1,"b":2},"id":1}`,
		`{"jsonrpc":"2.0","method":"byPosition","params":[1,2],"id":1}`,
	} {
		out, err := s.ServeMessage(context.Background(), []byte(msg))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.False(t, resp.isError())
		require.JSONEq(t, `{"sum":3}`, string(resp.result))
	}
}

func TestDefaultDecoderOmittedParams(t *testing.T) {
	s := NewServer()
	var seen Params
	called := false
	s.Register("probe", func(_ context.Context, params Params) (jsontext.Value, error) {
		seen, called = params, true
		return jsontext.Value(`"ok"`), nil
	})

	// Omitting the member is the only way to send no parameters; "params":null
	// is a present member holding a non-structured value, which §4.2 forbids.
	out, err := s.ServeMessage(context.Background(),
		[]byte(`{"jsonrpc":"2.0","method":"probe","id":1}`))
	require.NoError(t, err)
	resp := decodeResponse(t, out)
	require.False(t, resp.isError())
	require.True(t, called)
	require.True(t, seen.IsZero())
}

func TestDecodeErrorEchoesRecoveredID(t *testing.T) {
	s := newTestServer(t)

	t.Run("id read before the failure is echoed", func(t *testing.T) {
		// The id precedes the offending member, so the decoder has it in hand.
		_, _, id := decodeError(t, s, `{"jsonrpc":"2.0","id":7,"method":"add","params":5}`)
		require.JSONEq(t, "7", id.String())
	})

	t.Run("id after the failure is not recoverable", func(t *testing.T) {
		_, _, id := decodeError(t, s, `{"jsonrpc":"2.0","method":"add","params":5,"id":7}`)
		require.JSONEq(t, "null", id.String())
	})

	t.Run("unusable id is not echoed", func(t *testing.T) {
		_, _, id := decodeError(t, s, `{"jsonrpc":"2.0","id":{"bad":1},"method":"add","params":5}`)
		require.JSONEq(t, "null", id.String())
	})

	t.Run("wrong version still echoes the id", func(t *testing.T) {
		// The version verdict belongs to ServeRequest precisely so the id survives.
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"1.0","method":"add","id":9}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.Equal(t, CodeInvalidRequest, resp.error.Code())
		require.JSONEq(t, "9", resp.id.String())
	})
}

// The server's options are payload-only: an unmarshaler for Request or a
// marshaler for Response or Error never reaches the envelope.
func TestSetOptionsDoesNotReachTheEnvelope(t *testing.T) {
	s := NewServer()
	s.SetOptions(
		json.WithUnmarshalers(json.UnmarshalFromFunc(func(*jsontext.Decoder, *Request) error {
			return errors.New("request unmarshaler ran")
		})),
		json.WithMarshalers(json.JoinMarshalers(
			json.MarshalToFunc(func(*jsontext.Encoder, Response) error {
				return errors.New("response marshaler ran")
			}),
			json.MarshalToFunc(func(*jsontext.Encoder, Error) error {
				return errors.New("error marshaler ran")
			}),
		)),
	)
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})

	t.Run("single", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1}`))
		require.NoError(t, err)
		require.JSONEq(t, `{"jsonrpc":"2.0","result":{"sum":3},"id":1}`, string(out))
	})

	t.Run("batch", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), []byte(`[
			{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1},
			{"jsonrpc":"2.0","method":"missing","id":2}
		]`))
		require.NoError(t, err)
		require.JSONEq(t, `[
			{"jsonrpc":"2.0","result":{"sum":3},"id":1},
			{"jsonrpc":"2.0","error":{"code":-32601,"message":"method not found: missing"},"id":2}
		]`, string(out))
	})

	t.Run("a message that never reaches ServeRequest", func(t *testing.T) {
		code, _, _ := decodeError(t, s, `{`)
		require.Equal(t, CodeParseError, code)
	})
}

func TestSetOptionsParamsUnmarshaler(t *testing.T) {
	const msg = `{"jsonrpc":"2.0","method":"echo","params":{"t":"21.5C"},"id":1}`

	t.Run("without options the string is Invalid params", func(t *testing.T) {
		s := NewServer()
		s.Register("echo", echoTemp)
		code, _, _ := decodeError(t, s, msg)
		require.Equal(t, CodeInvalidParams, code)
	})

	t.Run("the installed unmarshaler decodes P", func(t *testing.T) {
		var calls int
		s := NewServer()
		s.SetOptions(json.WithUnmarshalers(tempUnmarshaler(&calls)))
		s.Register("echo", echoTemp)

		out, err := s.ServeMessage(context.Background(), []byte(msg))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.False(t, resp.isError())
		require.Equal(t, 1, calls)
		// No marshaler was installed, so the result is the default number.
		require.JSONEq(t, `{"t":21.5}`, string(resp.result))
	})

	t.Run("omitted params never reach the unmarshaler", func(t *testing.T) {
		var calls int
		s := NewServer()
		s.SetOptions(json.WithUnmarshalers(tempUnmarshaler(&calls)))
		s.Register("echo", echoTemp)

		out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"echo","id":1}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.False(t, resp.isError())
		require.Equal(t, 0, calls)
		require.JSONEq(t, `{"t":0}`, string(resp.result))
	})
}

func TestSetOptionsResultMarshaler(t *testing.T) {
	s := NewServer()
	s.SetOptions(json.WithMarshalers(tempMarshaler))
	s.Register("echo", echoTemp)

	out, err := s.ServeMessage(context.Background(),
		[]byte(`{"jsonrpc":"2.0","method":"echo","params":{"t":21.5},"id":1}`))
	require.NoError(t, err)
	// Check the bytes, not a decoded value: the marshaler's output must be
	// what reaches the wire.
	require.JSONEq(t, `{"jsonrpc":"2.0","result":{"t":"21.5C"},"id":1}`, string(out))
}

func TestSetOptionsAppliesToParamsAndBatch(t *testing.T) {
	s := NewServer()
	s.SetOptions(json.MatchCaseInsensitiveNames(true))
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})

	t.Run("json option reaches the params decode", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(),
			[]byte(`{"jsonrpc":"2.0","method":"add","params":{"A":1,"B":2},"id":1}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.False(t, resp.isError())
		require.JSONEq(t, `{"sum":3}`, string(resp.result))
	})

	t.Run("json option does not loosen the envelope", func(t *testing.T) {
		// The envelope is token-walked, so member matching there is exact.
		code, msg, _ := decodeError(t, s, `{"jsonrpc":"2.0","Method":"add","id":1}`)
		require.Equal(t, CodeInvalidRequest, code)
		require.Equal(t, "missing method", msg)
	})

	t.Run("batch split still isolates a duplicate to its element", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), []byte(`[
			{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":1},
			{"jsonrpc":"2.0","method":"add","method":"boom","id":2}
		]`))
		require.NoError(t, err)
		resps := decodeResponses(t, out)
		require.Len(t, resps, 2)
		require.False(t, resps[0].isError())
		require.True(t, resps[1].isError())
		require.Equal(t, CodeInvalidRequest, resps[1].error.Code())
	})
}

func TestSetOptionsPanicsAfterRegister(t *testing.T) {
	s := newTestServer(t)
	require.Panics(t, func() { s.SetOptions(json.WithMarshalers(tempMarshaler)) })
}

func TestRawWithOptions(t *testing.T) {
	// One method gets its own options through NewRequestHandler; the server's
	// options stay at their defaults, as the sibling method shows.
	s := NewServer()
	opts := json.JoinOptions(json.WithUnmarshalers(tempUnmarshaler(nil)), json.WithMarshalers(tempMarshaler))
	s.RegisterRequestHandler("strings", NewRequestHandler(echoTemp, opts))
	s.Register("numbers", echoTemp)

	out, err := s.ServeMessage(context.Background(),
		[]byte(`{"jsonrpc":"2.0","method":"strings","params":{"t":"21.5C"},"id":1}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"jsonrpc":"2.0","result":{"t":"21.5C"},"id":1}`, string(out))

	code, _, _ := decodeError(t, s, `{"jsonrpc":"2.0","method":"numbers","params":{"t":"21.5C"},"id":2}`)
	require.Equal(t, CodeInvalidParams, code)
}

// errDBUnavailable stands in for an application sentinel a handler wraps and
// an ErrorHandler recognizes.
var errDBUnavailable = errors.New("db unavailable")

func TestSetErrorHandlerSanitizesUnclassifiedErrors(t *testing.T) {
	var logged error
	s := NewServer()
	s.SetErrorHandler(func(ctx context.Context, req Request, err error) Error {
		if e, ok := FromError(err); ok {
			return e
		}
		logged = err
		return NewError(CodeServerError, "internal error")
	})
	s.Register("boom", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("dial postgres://user:hunter2@db: refused")
	})

	code, msg, _ := decodeError(t, s, `{"jsonrpc":"2.0","method":"boom","id":1}`)
	require.Equal(t, CodeServerError, code)
	// The detail stayed with the operator instead of going to the client.
	require.Equal(t, "internal error", msg)
	require.EqualError(t, logged, "dial postgres://user:hunter2@db: refused")
}

func TestErrorHandlerCannotChangeResponseID(t *testing.T) {
	s := NewServer()
	s.SetErrorHandler(func(_ context.Context, req Request, err error) Error {
		req.id = StringID("hijacked")
		return DefaultErrorHandler(context.Background(), req, err)
	})
	s.Register("boom", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("boom")
	})
	ctx := context.Background()

	t.Run("serve failure", func(t *testing.T) {
		_, _, id := decodeError(t, s, `{"jsonrpc":"2.0","method":"boom","id":1}`)
		require.Equal(t, IntID(1), id)
		_, _, id = decodeError(t, s, `{"jsonrpc":"2.0","method":"missing","id":2}`)
		require.Equal(t, IntID(2), id)
	})

	t.Run("decode failure", func(t *testing.T) {
		out, err := s.ServeMessage(ctx, jsontext.Value(`{"jsonrpc":"2.0","id":3,"method":"boom","extra":1}`))
		require.NoError(t, err)
		var resp Response
		require.NoError(t, json.Unmarshal(out, &resp))
		require.Equal(t, IntID(3), resp.id)
	})

	t.Run("batch decode failure", func(t *testing.T) {
		out, err := s.ServeMessage(ctx, jsontext.Value(`[{"jsonrpc":"2.0","id":4,"method":"boom","extra":1}]`))
		require.NoError(t, err)
		resps, err := DecodeResponses(out)
		require.NoError(t, err)
		require.Len(t, resps, 1)
		require.Equal(t, IntID(4), resps[0].id)
	})
}

func TestErrorHandlerSeesClassifiedErrors(t *testing.T) {
	// An Error a component raised still reaches the handler, so its message can
	// be replaced.
	s := NewServer()
	s.SetErrorHandler(func(_ context.Context, _ Request, err error) Error {
		e, ok := FromError(err)
		require.True(t, ok, "expected the component's Error, got %T", err)
		return NewError(e.Code(), "no such method")
	})

	code, msg, _ := decodeError(t, s, `{"jsonrpc":"2.0","method":"missing","id":1}`)
	require.Equal(t, CodeMethodNotFound, code)
	require.Equal(t, "no such method", msg)
}

func TestParamsError(t *testing.T) {
	const badParams = `{"jsonrpc":"2.0","method":"add","params":{"a":"x"},"id":1}`
	add := func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	}

	t.Run("default handler sends the cause's message as Invalid params", func(t *testing.T) {
		s := NewServer()
		s.Register("add", add)
		want := json.Unmarshal([]byte(`{"a":"x"}`), new(addParams))
		require.Error(t, want)
		code, msg, _ := decodeError(t, s, badParams)
		require.Equal(t, CodeInvalidParams, code)
		require.Equal(t, want.Error(), msg)
	})

	t.Run("custom handler and middleware reach the cause", func(t *testing.T) {
		var inMiddleware error
		s := NewServer()
		s.SetErrorHandler(func(_ context.Context, _ Request, err error) Error {
			pe, ok := errors.AsType[*ParamsError](err)
			require.True(t, ok, "got %T", err)
			se, ok := errors.AsType[*json.SemanticError](pe)
			require.True(t, ok, "got %T", pe.Err)
			return NewError(CodeInvalidParams, "bad value at "+string(se.JSONPointer))
		})
		s.Use(func(next RequestHandler) RequestHandler {
			return func(ctx context.Context, req Request) (Response, error) {
				out, err := next(ctx, req)
				inMiddleware = err
				return out, err
			}
		})
		s.Register("add", add)

		code, msg, _ := decodeError(t, s, badParams)
		require.Equal(t, CodeInvalidParams, code)
		require.Equal(t, "bad value at /a", msg)
		_, ok := errors.AsType[*ParamsError](inMiddleware)
		require.True(t, ok, "got %T", inMiddleware)
	})

	// JSON failures that are not about params are the server's own.
	for name, fn := range map[string]Handler[struct{}, any]{
		"result that does not encode": func(context.Context, struct{}) (any, error) {
			return make(chan int), nil
		},
		"handler's own SemanticError": func(context.Context, struct{}) (any, error) {
			return nil, json.Unmarshal([]byte(`"x"`), new(int))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewServer()
			s.Register("m", fn)

			_, err := s.ServeRequest(context.Background(), NewRequest("m", Params{}, IntID(1)))
			_, ok := errors.AsType[*json.SemanticError](err)
			require.True(t, ok, "got %T", err)
			_, ok = errors.AsType[*ParamsError](err)
			require.False(t, ok)

			code, _, _ := decodeError(t, s, `{"jsonrpc":"2.0","method":"m","id":1}`)
			require.Equal(t, CodeInternalError, code)
		})
	}
}

func TestErrorHandlerRunsOncePerBatchFailure(t *testing.T) {
	var methods []string
	s := NewServer()
	s.SetErrorHandler(func(ctx context.Context, req Request, err error) Error {
		methods = append(methods, req.Method())
		return DefaultErrorHandler(ctx, req, err)
	})
	s.Register("ok", func(context.Context, struct{}) (any, error) { return nil, nil })
	s.Register("boom", func(context.Context, struct{}) (any, error) { return nil, errors.New("boom") })

	out, err := s.ServeMessage(context.Background(), []byte(`[
		{"jsonrpc":"2.0","method":"boom","id":1},
		{"jsonrpc":"2.0","method":"ok","id":2},
		{"jsonrpc":"2.0","method":"boom"},
		{"jsonrpc":"2.0","method":"missing","id":3},
		{"jsonrpc":"2.0","method":"undecodable","params":5}
	]`))
	require.NoError(t, err)
	require.Len(t, decodeResponses(t, out), 4)
	require.Equal(t, []string{"boom", "boom", "missing", "undecodable"}, methods)
}

func TestErrorHandlerReceivesRequest(t *testing.T) {
	var gotMethod string
	var gotID ID
	s := NewServer()
	s.SetErrorHandler(func(_ context.Context, req Request, err error) Error {
		gotMethod, gotID = req.Method(), req.ID()
		return DefaultErrorHandler(context.Background(), req, err)
	})
	s.Register("boom", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("boom")
	})

	decodeError(t, s, `{"jsonrpc":"2.0","method":"boom","id":7}`)
	require.Equal(t, "boom", gotMethod)
	require.JSONEq(t, "7", gotID.String())
}

func TestErrorHandlerObservesNotificationFailure(t *testing.T) {
	var seen error
	var wasNotification bool
	s := NewServer()
	s.SetErrorHandler(func(_ context.Context, req Request, err error) Error {
		seen, wasNotification = err, req.IsNotification()
		return NewError(CodeInternalError, "unused")
	})
	s.Register("boom", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("boom")
	})

	// The spec allows no reply, but the failure is no longer silent.
	out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"boom"}`))
	require.NoError(t, err)
	require.Nil(t, out)
	require.EqualError(t, seen, "boom")
	require.True(t, wasNotification)
}

func TestErrorHandlerCoversDecodePath(t *testing.T) {
	t.Run("envelope decode", func(t *testing.T) {
		var got Request
		s := NewServer()
		s.SetErrorHandler(func(_ context.Context, req Request, err error) Error {
			got = req
			return NewError(CodeServerError, "rejected")
		})
		s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
			return addResult{Sum: p.A + p.B}, nil
		})

		// id precedes the offending member, so the decoder had read it before
		// it failed and the handler sees it.
		code, msg, _ := decodeError(t, s, `{"jsonrpc":"2.0","id":1,"method":"add","params":5}`)
		require.Equal(t, CodeServerError, code)
		require.Equal(t, "rejected", msg)
		require.Equal(t, "add", got.Method())
		require.JSONEq(t, "1", got.ID().String())
	})

	t.Run("batch-level failure passes a zero request", func(t *testing.T) {
		var called bool
		s := NewServer()
		s.SetErrorHandler(func(_ context.Context, req Request, err error) Error {
			called = true
			require.Zero(t, req, "no request could be decoded")
			return NewError(CodeServerError, "rejected")
		})
		s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
			return addResult{Sum: p.A + p.B}, nil
		})

		code, _, _ := decodeError(t, s, `[]`)
		require.True(t, called)
		require.Equal(t, CodeServerError, code)
	})
}

func TestMiddlewareCanWrapErrors(t *testing.T) {
	// Wrapping is what a plain error return buys: the middleware adds context
	// with %w and the ErrorHandler still recognizes the sentinel underneath.
	s := NewServer()
	s.SetErrorHandler(func(ctx context.Context, req Request, err error) Error {
		if errors.Is(err, errDBUnavailable) {
			return withData(NewError(CodeServerError, "service unavailable"),
				map[string]string{"detail": err.Error()})
		}
		return DefaultErrorHandler(ctx, req, err)
	})
	s.Use(func(next RequestHandler) RequestHandler {
		return func(ctx context.Context, req Request) (Response, error) {
			out, err := next(ctx, req)
			if err != nil {
				return Response{}, fmt.Errorf("lookup: %w", err)
			}
			return out, nil
		}
	})
	s.Register("lookup", func(context.Context, struct{}) (any, error) {
		return nil, fmt.Errorf("query users: %w", errDBUnavailable)
	})

	out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"lookup","id":1}`))
	require.NoError(t, err)
	resp := decodeResponse(t, out)
	require.True(t, resp.isError())
	require.Equal(t, CodeServerError, resp.error.Code())
	require.Equal(t, "service unavailable", resp.error.Message())
	var data struct {
		Detail string `json:"detail"`
	}
	require.NoError(t, resp.error.DecodeData(&data))
	require.Equal(t, "lookup: query users: db unavailable", data.Detail)
}

func TestSetErrorHandlerPanics(t *testing.T) {
	t.Run("nil handler", func(t *testing.T) {
		s := NewServer()
		require.Panics(t, func() { s.SetErrorHandler(nil) })
	})

	t.Run("after a method is registered", func(t *testing.T) {
		s := newTestServer(t)
		require.Panics(t, func() {
			s.SetErrorHandler(func(context.Context, Request, error) Error { return Error{} })
		})
	})
}

func TestServeRejectsInvalidResult(t *testing.T) {
	s := NewServer()
	s.Register("bad", func(context.Context, Params) (jsontext.Value, error) {
		return jsontext.Value(`{"a":`), nil
	})

	out, err := s.ServeMessage(context.Background(), jsontext.Value(`{"jsonrpc":"2.0","method":"bad","id":1}`))
	require.NoError(t, err)

	var resp Response
	require.NoError(t, json.Unmarshal(out, &resp))
	require.Equal(t, IntID(1), resp.ID())
	e, ok := resp.Error()
	require.True(t, ok)
	require.Equal(t, CodeInternalError, e.Code())
}

// rangeParams returns an Error from its own unmarshaler. Validation belongs in
// the handler or middleware; a decode failure is always Invalid params.
type rangeParams struct{ N int }

func (p *rangeParams) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	var raw struct {
		N int `json:"n"`
	}
	if err := json.UnmarshalDecode(d, &raw); err != nil {
		return err
	}
	if raw.N < 0 {
		return withData(NewError(-32001, "n out of range"), map[string]int{"n": raw.N}).Err()
	}
	p.N = raw.N
	return nil
}

func TestTypedParamsUnmarshalerError(t *testing.T) {
	s := NewServer()
	s.Register("check", func(_ context.Context, p rangeParams) (int, error) { return p.N, nil })

	t.Run("an Error from the unmarshaler is Invalid params", func(t *testing.T) {
		out, err := s.ServeMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"check","params":{"n":-1},"id":1}`))
		require.NoError(t, err)
		resp := decodeResponse(t, out)
		require.True(t, resp.isError())
		require.Equal(t, CodeInvalidParams, resp.error.Code())
		require.Empty(t, resp.error.Data())
	})

	t.Run("other decode errors are Invalid params", func(t *testing.T) {
		code, _, _ := decodeError(t, s, `{"jsonrpc":"2.0","method":"check","params":{"n":"x"},"id":1}`)
		require.Equal(t, CodeInvalidParams, code)
	})
}

func TestSetBatchModePanics(t *testing.T) {
	t.Run("after register", func(t *testing.T) {
		s := newTestServer(t)
		require.Panics(t, func() { s.SetBatchMode(BatchConcurrent) })
	})
	t.Run("unknown mode", func(t *testing.T) {
		require.Panics(t, func() { NewServer().SetBatchMode(BatchMode(99)) })
	})
}

func TestBatchModeString(t *testing.T) {
	require.Equal(t, "BatchSequential", BatchSequential.String())
	require.Equal(t, "BatchConcurrent", BatchConcurrent.String())
	require.Equal(t, "BatchMode(7)", BatchMode(7).String())
}

// newModeServer is newTestServer with the given batch mode.
func newModeServer(t *testing.T, m BatchMode) *Server {
	t.Helper()
	s := NewServer()
	s.SetBatchMode(m)
	s.Register("add", func(_ context.Context, p addParams) (addResult, error) {
		return addResult{Sum: p.A + p.B}, nil
	})
	return s
}

func TestBatchModesSameOutput(t *testing.T) {
	cases := []struct {
		name string
		data string
	}{
		{"mixed calls and notifications", `[
			{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2}},
			{"jsonrpc":"2.0","method":"add","params":{"a":2,"b":3},"id":7}
		]`},
		{"all notifications", `[
			{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2}},
			{"jsonrpc":"2.0","method":"missing"}
		]`},
		{"mixed valid and invalid", `[
			{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":2},"id":"ok"},
			"garbage",
			{"jsonrpc":"2.0","method":"add","params":{"a":0,"b":0}},
			{"jsonrpc":"1.0","method":"add","id":9},
			{"jsonrpc":"2.0","method":"missing","id":10}
		]`},
		{"single element", `[{"jsonrpc":"2.0","method":"add","params":{"a":1,"b":1},"id":1}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seq, err := newModeServer(t, BatchSequential).ServeMessage(context.Background(), []byte(tc.data))
			require.NoError(t, err)
			con, err := newModeServer(t, BatchConcurrent).ServeMessage(context.Background(), []byte(tc.data))
			require.NoError(t, err)
			require.Equal(t, string(seq), string(con))
		})
	}
}

func TestBatchConcurrentUncapped(t *testing.T) {
	// One P, yet every element must be in flight at once for any to finish.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	const n = 8

	var arrived sync.WaitGroup
	arrived.Add(n)
	s := NewServer()
	s.SetBatchMode(BatchConcurrent)
	s.Register("wait", func(ctx context.Context, _ struct{}) (bool, error) {
		arrived.Done()
		done := make(chan struct{})
		go func() { arrived.Wait(); close(done) }()
		select {
		case <-done:
			return true, nil
		case <-time.After(5 * time.Second):
			return false, errors.New("elements did not all run at once")
		}
	})
	var b strings.Builder
	b.WriteString("[")
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"jsonrpc":"2.0","method":"wait","id":%d}`, i)
	}
	b.WriteString("]")
	out, err := s.ServeMessage(context.Background(), []byte(b.String()))
	require.NoError(t, err)
	resps := decodeResponses(t, out)
	require.Len(t, resps, n)
	for _, r := range resps {
		require.False(t, r.isError(), "%v", r.error)
	}
}

func TestBatchConcurrentPreservesOrder(t *testing.T) {
	s := NewServer()
	s.SetBatchMode(BatchConcurrent)
	s.Register("sleep", func(_ context.Context, ms []int) (int, error) {
		time.Sleep(time.Duration(ms[0]) * time.Millisecond)
		return ms[0], nil
	})
	var b strings.Builder
	b.WriteString("[")
	const n = 8
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		// Later elements sleep less, so they finish first.
		fmt.Fprintf(&b, `{"jsonrpc":"2.0","method":"sleep","params":[%d],"id":%d}`, (n-i)*5, i)
	}
	b.WriteString("]")
	out, err := s.ServeMessage(context.Background(), []byte(b.String()))
	require.NoError(t, err)
	resps := decodeResponses(t, out)
	require.Len(t, resps, n)
	for i, r := range resps {
		require.JSONEq(t, strconv.Itoa(i), r.id.String())
	}
}

func TestBatchConcurrentPanicReachesCaller(t *testing.T) {
	var served atomic.Int32
	s := NewServer()
	s.SetBatchMode(BatchConcurrent)
	s.Register("ok", func(_ context.Context, _ struct{}) (bool, error) {
		time.Sleep(10 * time.Millisecond)
		served.Add(1)
		return true, nil
	})
	sentinel := errors.New("sentinel")
	s.Register("panic", func(_ context.Context, _ struct{}) (bool, error) {
		panic(sentinel)
	})
	data := []byte(`[
		{"jsonrpc":"2.0","method":"ok","id":1},
		{"jsonrpc":"2.0","method":"panic","id":2},
		{"jsonrpc":"2.0","method":"ok","id":3},
		{"jsonrpc":"2.0","method":"ok","id":4}
	]`)

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		s.ServeMessage(context.Background(), data)
	}()
	// The handler's own value, not a wrapper, as in sequential mode.
	require.Same(t, sentinel, recovered)
	require.Equal(t, int32(3), served.Load())
}
