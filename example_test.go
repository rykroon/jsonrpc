package jsonrpc_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/rykroon/jsonrpc"
)

// ExampleServer registers a typed method and dispatches a request.
func ExampleServer() {
	s := jsonrpc.NewServer()
	s.Register("add", func(_ context.Context, p struct {
		A int `json:"a"`
		B int `json:"b"`
	}) (int, error) {
		return p.A + p.B, nil
	})

	params, _ := jsonrpc.NewParams(jsontext.Value(`{"a":2,"b":3}`))
	resp, _ := s.HandleRequest(context.Background(), jsonrpc.NewRequest("add", params, jsonrpc.IntID(1)))
	out, _ := json.Marshal(resp)
	fmt.Println(string(out))
	// Output: {"jsonrpc":"2.0","result":5,"id":1}
}

// greetParams is a struct because §4.2 requires structured params: a bare
// "world" is not a legal params value.
type greetParams struct {
	Name string `json:"name"`
}

func greet(_ context.Context, p greetParams) (string, error) {
	return "hello " + p.Name, nil
}

// ExampleClient_Call makes a one-line method call: params are marshaled,
// the id is generated, and the result is decoded into the target.
func ExampleClient_Call() {
	s := jsonrpc.NewServer()
	s.Register("greet", greet)

	c := jsonrpc.NewClient(s.Sender())

	var greeting string
	if err := c.Call(context.Background(), "greet", greetParams{Name: "world"}, &greeting); err != nil {
		fmt.Println("call failed:", err)
		return
	}
	fmt.Println(greeting)
	// Output: hello world
}

// ExampleClient_SetIDGenerator replaces the default counter with a custom id
// scheme. The generator is where to record ids, e.g. to correlate logs.
func ExampleClient_SetIDGenerator() {
	s := jsonrpc.NewServer()
	s.Register("greet", greet)

	c := jsonrpc.NewClient(s.Sender())
	var n atomic.Int64
	c.SetIDGenerator(func() jsonrpc.ID {
		id := jsonrpc.StringID(fmt.Sprintf("greet-%d", n.Add(1)))
		fmt.Println("sending", id)
		return id
	})

	var greeting string
	if err := c.Call(context.Background(), "greet", greetParams{Name: "world"}, &greeting); err != nil {
		fmt.Println("call failed:", err)
		return
	}
	fmt.Println(greeting)
	// Output:
	// sending "greet-1"
	// hello world
}

// ExampleClient_Send builds a Request with the constructors and sends it
// through an in-process Server.
func ExampleClient_Send() {
	s := jsonrpc.NewServer()
	s.Register("greet", greet)

	c := jsonrpc.NewClient(s.Sender())

	params, err := jsonrpc.NewParams(greetParams{Name: "world"})
	if err != nil {
		fmt.Println("bad params:", err)
		return
	}
	resp, err := c.Send(context.Background(), jsonrpc.NewRequest("greet", params, jsonrpc.IntID(1)))
	if err != nil {
		fmt.Println("transport error:", err)
		return
	}
	if e, ok := resp.Error(); ok {
		fmt.Println("rpc error:", e)
		return
	}
	var greeting string
	_ = resp.DecodeResult(&greeting)
	fmt.Println(greeting)
	// Output: hello world
}

// ExampleClient_SendBatch sends several requests in one message and looks
// each response up by id.
func ExampleClient_SendBatch() {
	s := jsonrpc.NewServer()
	s.Register("greet", greet)

	c := jsonrpc.NewClient(s.Sender())

	var b jsonrpc.RequestBatch
	for i, name := range []string{"alice", "bob"} {
		params, err := jsonrpc.NewParams(greetParams{Name: name})
		if err != nil {
			fmt.Println("bad params:", err)
			return
		}
		b.AddRequest(jsonrpc.NewRequest("greet", params, jsonrpc.IntID(i+1)))
	}
	b.AddRequest(jsonrpc.NewRequest("missing", jsonrpc.Params{}, jsonrpc.IntID(3)))

	rb, err := c.SendBatch(context.Background(), b...)
	if err != nil {
		fmt.Println("batch failed:", err)
		return
	}
	for _, req := range b {
		var greeting string
		if err := rb.DecodeResult(req.ID(), &greeting); err != nil {
			e, _ := jsonrpc.FromError(err)
			fmt.Printf("%s: error %d\n", req.ID(), e.Code())
			continue
		}
		fmt.Printf("%s: %s\n", req.ID(), greeting)
	}
	// Output:
	// 1: hello alice
	// 2: hello bob
	// 3: error -32601
}

// ExampleMethodDispatcher serves methods without a Server.
func ExampleMethodDispatcher() {
	md := jsonrpc.MethodDispatcher{}
	md.Register("greet", greet)
	h := jsonrpc.NewMessageHandler(md)

	in := []byte(`{"jsonrpc":"2.0","method":"greet","params":{"name":"alice"},"id":1}`)
	out, _ := h.HandleMessage(context.Background(), in)
	fmt.Println(string(out))
	// Output: {"jsonrpc":"2.0","result":"hello alice","id":1}
}

// ExampleRequestFromContext reads the request's id inside a typed method.
func ExampleRequestFromContext() {
	s := jsonrpc.NewServer()
	s.Register("whoami", func(ctx context.Context, _ struct{}) (string, error) {
		req, _ := jsonrpc.RequestFromContext(ctx)
		return fmt.Sprintf("%s, request %s", req.Method(), req.ID()), nil
	})

	in := []byte(`{"jsonrpc":"2.0","method":"whoami","id":7}`)
	out, _ := s.HandleMessage(context.Background(), in)
	fmt.Println(string(out))
	// Output: {"jsonrpc":"2.0","result":"whoami, request 7","id":7}
}

// ExampleMiddleware composes a cross-cutting concern with a typed handler. The
// middleware sees the Request with its Params undecoded, so it never touches
// the typed pipeline.
func ExampleMiddleware() {
	// logging knows nothing about the handler's parameter or result types. The
	// RequestHandlerFunc makes a func literal a RequestHandler.
	logging := func(next jsonrpc.RequestHandler) jsonrpc.RequestHandler {
		return jsonrpc.RequestHandlerFunc(func(ctx context.Context, req jsonrpc.Request) (jsonrpc.Response, error) {
			fmt.Printf("calling %s with params: %s\n", req.Method(), req.Params())
			return next.HandleRequest(ctx, req)
		})
	}

	s := jsonrpc.NewServer()
	s.Use(logging) // applied to every request
	s.Register("add", func(_ context.Context, p struct {
		A int `json:"a"`
		B int `json:"b"`
	}) (int, error) {
		return p.A + p.B, nil
	})

	in := []byte(`{"jsonrpc":"2.0","method":"add","params":{"a":2,"b":3},"id":1}`)
	out, _ := s.HandleMessage(context.Background(), in)
	fmt.Println(string(out))
	// Output:
	// calling add with params: {"a":2,"b":3}
	// {"jsonrpc":"2.0","result":5,"id":1}
}

// ExampleServer_HandleMessage shows the byte-level entry point used by
// transport adapters that work in raw messages.
func ExampleServer_HandleMessage() {
	s := jsonrpc.NewServer()
	// The spec allows params to be an object or an array only, so a typed
	// handler takes a struct or a slice, not a bare string.
	s.Register("echo", func(_ context.Context, p struct {
		Msg string `json:"msg"`
	}) (string, error) {
		return p.Msg, nil
	})

	in := []byte(`{"jsonrpc":"2.0","method":"echo","params":{"msg":"ping"},"id":1}`)
	out, _ := s.HandleMessage(context.Background(), in)
	fmt.Println(string(out))
	// Output: {"jsonrpc":"2.0","result":"ping","id":1}
}

// ExampleServer_SetOptions installs json/v2 options every typed method decodes
// and marshals with. Here a marshaler renders time.Time as Unix seconds without
// the result type carrying a MarshalJSONTo method of its own.
func ExampleServer_SetOptions() {
	s := jsonrpc.NewServer()
	s.SetOptions(json.WithMarshalers(
		json.MarshalToFunc(func(e *jsontext.Encoder, t time.Time) error {
			return e.WriteToken(jsontext.Int(t.Unix()))
		}),
	))
	s.Register("epoch", func(_ context.Context, _ struct{}) (struct {
		At time.Time `json:"at"`
	}, error) {
		return struct {
			At time.Time `json:"at"`
		}{At: time.Date(2009, time.November, 10, 23, 0, 0, 0, time.UTC)}, nil
	})

	out, _ := s.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"epoch","id":1}`))
	fmt.Println(string(out))
	// Output: {"jsonrpc":"2.0","result":{"at":1257894000},"id":1}
}

// ExampleClient_SetOptions gives the client the inverse of the wire form the
// server installed, so an in-process pair agrees on Unix seconds.
func ExampleClient_SetOptions() {
	type stamp struct {
		At time.Time `json:"at"`
	}
	epochSeconds := json.JoinOptions(
		json.WithMarshalers(json.MarshalToFunc(func(e *jsontext.Encoder, t time.Time) error {
			return e.WriteToken(jsontext.Int(t.Unix()))
		})),
		json.WithUnmarshalers(json.UnmarshalFromFunc(func(d *jsontext.Decoder, t *time.Time) error {
			var sec int64
			if err := json.UnmarshalDecode(d, &sec); err != nil {
				return err
			}
			*t = time.Unix(sec, 0).UTC()
			return nil
		})),
	)

	s := jsonrpc.NewServer()
	s.SetOptions(epochSeconds)
	s.Register("echo", func(_ context.Context, p stamp) (stamp, error) { return p, nil })

	c := jsonrpc.NewClient(s.Sender())
	c.SetOptions(epochSeconds) // without this the params go out as RFC 3339

	var got stamp
	if err := c.Call(context.Background(), "echo", stamp{At: time.Unix(1257894000, 0)}, &got); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(got.At.UTC())
	// Output: 2009-11-10 23:00:00 +0000 UTC
}

// ExampleServer_SetErrorHandler keeps an unclassified failure's detail off the
// wire. Params that did not decode are a *ParamsError, checked first; an error
// carrying a jsonrpc.Error is already safe to send; anything else becomes a
// fixed message.
func ExampleServer_SetErrorHandler() {
	s := jsonrpc.NewServer()
	s.SetErrorHandler(func(_ context.Context, req jsonrpc.Request, err error) jsonrpc.Error {
		if pe, ok := errors.AsType[*jsonrpc.ParamsError](err); ok {
			return jsonrpc.NewError(jsonrpc.CodeInvalidParams, pe.Err.Error())
		}
		if e, ok := jsonrpc.FromError(err); ok {
			return e
		}
		fmt.Printf("log: rpc %s failed: %v\n", req.Method(), err)
		return jsonrpc.NewError(jsonrpc.CodeInternalError, "internal error")
	})
	s.Register("lookup", func(_ context.Context, _ struct{}) (string, error) {
		return "", errors.New("dial postgres://user:hunter2@db: connection refused")
	})

	out, _ := s.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"lookup","id":1}`))
	fmt.Println(string(out))
	// Output:
	// log: rpc lookup failed: dial postgres://user:hunter2@db: connection refused
	// {"jsonrpc":"2.0","error":{"code":-32603,"message":"internal error"},"id":1}
}
